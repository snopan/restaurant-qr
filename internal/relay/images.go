package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/snopan/qr/protocol"
)

// Dish photos live on the POS. The relay keeps the ones the current menu
// names in memory, asking the POS for those it lacks whenever a menu
// arrives, and forgets the rest. Like everything else, they come back
// after a restart when the POS reconnects.

// setMenu takes a new menu from the POS, forgets photos it no longer names
// and asks for the ones it names that the relay lacks. The caller holds
// the lock.
func (r *Relay) setMenu(m protocol.Menu) {
	r.menu = m
	named := menuImages(m)
	for name := range r.images {
		if !named[name] {
			delete(r.images, name)
		}
	}
	var want []string
	for name := range named {
		if r.images[name] == nil && !r.asked[name] {
			want = append(want, name)
			r.asked[name] = true
		}
	}
	if len(want) == 0 {
		return
	}
	slices.Sort(want)
	r.sendToPOS(protocol.ImageWantMsg{Kind: protocol.KindImageWant, Names: want})
}

func menuImages(m protocol.Menu) map[string]bool {
	named := map[string]bool{}
	for _, c := range m.Categories {
		for _, it := range c.Items {
			if protocol.ValidImageName(it.Image) {
				named[it.Image] = true
			}
		}
	}
	return named
}

// takeImage stores a photo the POS sent, if the menu names it and it is
// the photo its name says. The caller holds the lock.
func (r *Relay) takeImage(data []byte) error {
	var m protocol.ImageMsg
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("image: %w", err)
	}
	delete(r.asked, m.Name)
	if !menuImages(r.menu)[m.Name] {
		return nil
	}
	if err := protocol.CheckImage(m.Name, m.Data); err != nil {
		return fmt.Errorf("image %s: %w", m.Name, err)
	}
	r.images[m.Name] = m.Data
	return nil
}

// customerMenu is m for customers: a copy, without photos the relay does
// not have yet, so the page never shows a broken one. The caller holds the
// lock. The takeaway menu names the same photos as the table menu.
func (r *Relay) customerMenu(m protocol.Menu) protocol.Menu {
	m.Categories = slices.Clone(m.Categories)
	for i, c := range m.Categories {
		c.Items = slices.Clone(c.Items)
		for j := range c.Items {
			if r.images[c.Items[j].Image] == nil {
				c.Items[j].Image = ""
			}
		}
		m.Categories[i] = c
	}
	return m
}

// getImage serves a dish photo. A photo's name is its content, so it can
// be cached for good.
func (r *Relay) getImage(w http.ResponseWriter, req *http.Request) {
	name := req.PathValue("name")
	r.mu.Lock()
	data := r.images[name]
	r.mu.Unlock()
	if data == nil {
		http.NotFound(w, req)
		return
	}
	h := w.Header()
	h.Set("Content-Type", protocol.ImageType(name))
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Write(data)
}
