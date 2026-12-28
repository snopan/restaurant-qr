// Package ntfy sends alerts to a phone through ntfy (https://ntfy.sh): the
// relay and the POS both use it for the things someone must act on, such
// as a takeaway order paid for but not printed in the kitchen, or a charge
// that keeps failing.
//
// Staff install the ntfy app and subscribe to the topic. The topic's URL,
// e.g. https://ntfy.sh/first-taste-<random>, is the only secret: anyone who
// knows it can read the alerts, so it is kept out of git like the other
// keys. A self-hosted or reserved topic can also take an access token.
//
// Sending never blocks the caller: alerts queue, and Run sends them with a
// few retries. An alert with the same Key as one sent in the last
// RepeatAfter is dropped, so a failure retried every few seconds alerts
// once, not hundreds of times.
package ntfy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Environment variables, or lines in an env file, that configure alerts.
const (
	EnvURL   = "NTFY_URL"   // https://ntfy.sh/<topic>
	EnvToken = "NTFY_TOKEN" // optional access token, tk_…
)

// RepeatAfter is how long an alert with the same Key is held back.
const RepeatAfter = 30 * time.Minute

// Priority is ntfy's: High and Urgent ring through do-not-disturb on most
// phones, if staff allow it in the app.
type Priority int

const (
	Default Priority = 3
	High    Priority = 4
	Urgent  Priority = 5
)

// Message is one alert.
type Message struct {
	// Key identifies what the alert is about, e.g. "kitchen-<order id>",
	// for RepeatAfter. Empty never holds back.
	Key      string
	Title    string
	Body     string
	Priority Priority
	// Tags are ntfy tags; ones naming an emoji show as it, e.g. "warning".
	Tags []string
	// Click is a URL opened when the alert is tapped; empty opens the app.
	Click string
}

// Config is where alerts go.
type Config struct {
	// URL is the topic's URL, e.g. https://ntfy.sh/first-taste-x7k2.
	URL   string
	Token string
	// Source names the sender in each alert, e.g. "POS" or "relay".
	Source string
}

// Notifier sends alerts. A nil Notifier drops them, for when alerts are not
// set up.
type Notifier struct {
	server, topic string
	token, source string
	client        *http.Client
	queue         chan Message
	now           func() time.Time

	mu   sync.Mutex
	sent map[string]time.Time
}

// New checks cfg and makes a Notifier. Start Run to send.
func New(cfg Config) (*Notifier, error) {
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("ntfy: %s must be a topic URL like https://ntfy.sh/<topic>", EnvURL)
	}
	topic := strings.Trim(u.Path, "/")
	if topic == "" || strings.Contains(topic, "/") {
		return nil, fmt.Errorf("ntfy: %s must name one topic, like https://ntfy.sh/<topic>", EnvURL)
	}
	return &Notifier{
		server: u.Scheme + "://" + u.Host, topic: topic,
		token: strings.TrimSpace(cfg.Token), source: cfg.Source,
		client: &http.Client{Timeout: 15 * time.Second},
		queue:  make(chan Message, 32),
		now:    time.Now,
		sent:   map[string]time.Time{},
	}, nil
}

// Load reads the Config from the environment, each variable missing there
// taken from envFile (NAME=value lines) if it is not "". ok is false when
// no URL is set anywhere: alerts are off.
func Load(envFile string) (cfg Config, ok bool, err error) {
	file := map[string]string{}
	if envFile != "" {
		if file, err = readEnvFile(envFile); err != nil {
			return Config{}, false, err
		}
	}
	get := func(name string) string {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
		return file[name]
	}
	cfg = Config{URL: get(EnvURL), Token: get(EnvToken)}
	return cfg, cfg.URL != "", nil
}

// Notify queues m. It never blocks: with the queue full, m is dropped and
// logged.
func (n *Notifier) Notify(m Message) {
	if n == nil {
		return
	}
	if m.Key != "" && !n.take(m.Key) {
		return
	}
	select {
	case n.queue <- m:
	default:
		log.Printf("ntfy: queue full, dropped %q", m.Title)
	}
}

// Clear forgets that key was sent, so the next alert with it goes at once:
// for when what it was about is fixed, and may break again.
func (n *Notifier) Clear(key string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.sent, key)
}

// take reports whether an alert with key may go now, and notes that it did.
func (n *Notifier) take(key string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	if at, ok := n.sent[key]; ok && now.Sub(at) < RepeatAfter {
		return false
	}
	n.sent[key] = now
	for k, at := range n.sent {
		if now.Sub(at) >= RepeatAfter {
			delete(n.sent, k)
		}
	}
	return true
}

// retryDelays are the pauses between tries to send one alert.
var retryDelays = []time.Duration{2 * time.Second, 10 * time.Second, time.Minute}

// Run sends queued alerts until ctx ends.
func (n *Notifier) Run(ctx context.Context) {
	if n == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-n.queue:
			n.sendWithRetries(ctx, m)
		}
	}
}

func (n *Notifier) sendWithRetries(ctx context.Context, m Message) {
	for attempt := 0; ; attempt++ {
		err := n.send(ctx, m)
		if err == nil {
			return
		}
		if attempt >= len(retryDelays) {
			log.Printf("ntfy: giving up on %q: %v", m.Title, err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryDelays[attempt]):
		}
	}
}

// send publishes m as JSON, which carries Chinese titles as they are
// (ntfy's headers would need encoding).
func (n *Notifier) send(ctx context.Context, m Message) error {
	title := m.Title
	if n.source != "" {
		title = n.source + ": " + title
	}
	msg := map[string]any{
		"topic": n.topic, "title": title, "message": m.Body,
		"priority": int(m.Priority), "tags": m.Tags,
	}
	if m.Click != "" {
		msg["click"] = m.Click
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.server, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
	res, err := n.client.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return errors.New("ntfy: " + res.Status)
	}
	return nil
}

func readEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	vars := map[string]string{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: want NAME=value", path, i+1)
		}
		vars[strings.TrimSpace(name)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return vars, nil
}
