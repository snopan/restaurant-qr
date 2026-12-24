package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/snopan/qr/protocol"
)

// testPNG is enough of a PNG for http.DetectContentType.
func testPNG(extra string) []byte { return []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR" + extra) }

func (p *fakePOS) readWant() protocol.ImageWantMsg {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, data, err := p.conn.Read(ctx)
	if err != nil {
		p.t.Fatalf("pos read: %v", err)
	}
	var m protocol.ImageWantMsg
	json.Unmarshal(data, &m)
	if m.Kind != protocol.KindImageWant {
		p.t.Fatalf("pos got %s, want an image-want", data)
	}
	return m
}

func menuWithImage(name string) protocol.Menu {
	m := testMenu
	m.Categories = slices.Clone(m.Categories)
	m.Categories[0].Items = slices.Clone(m.Categories[0].Items)
	m.Categories[0].Items[0].Image = name
	return m
}

func (e *env) tableImage() string {
	e.t.Helper()
	var view tableView
	e.get("/api/table?t="+e.signer.Token("A1"), &view)
	if view.Menu == nil {
		e.t.Fatal("no menu")
	}
	return view.Menu.Categories[0].Items[0].Image
}

func TestImages(t *testing.T) {
	e := newEnv(t, nil)
	photo := testPNG("rice")
	name, _ := protocol.ImageName(photo)
	hello := defaultHello()
	hello.Menu = menuWithImage(name)
	p := e.connect(hello)

	if want := p.readWant(); !slices.Equal(want.Names, []string{name}) {
		t.Fatalf("asked for %v, want [%s]", want.Names, name)
	}
	if got := e.tableImage(); got != "" {
		t.Fatalf("menu names %q before the relay has it", got)
	}

	// A photo that is not the one its name says is refused.
	p.send(protocol.ImageMsg{Kind: protocol.KindImage, Name: name, Data: testPNG("other")})
	p.send(protocol.ImageMsg{Kind: protocol.KindImage, Name: name, Data: photo})
	e.waitFor(func() bool { return e.tableImage() == name })

	res, err := http.Get(e.public.URL + Base + "/images/" + name)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(body) != string(photo) || res.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("GET image: %d %q %s", res.StatusCode, body, res.Header.Get("Content-Type"))
	}
	if cc := res.Header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}

	// A menu without the photo forgets it.
	p.send(protocol.MenuMsg{Kind: protocol.KindMenu, Menu: testMenu})
	e.waitFor(func() bool {
		res, err := http.Get(e.public.URL + Base + "/images/" + name)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == http.StatusNotFound
	})
}

// A photo the menu does not name is not kept, whatever the POS sends.
func TestImageNotOnMenu(t *testing.T) {
	e := newEnv(t, nil)
	p := e.connect(defaultHello())
	photo := testPNG("stray")
	name, _ := protocol.ImageName(photo)
	p.send(protocol.ImageMsg{Kind: protocol.KindImage, Name: name, Data: photo})
	p.send(protocol.MenuMsg{Kind: protocol.KindMenu, Menu: testMenu})
	time.Sleep(50 * time.Millisecond)
	e.relay.mu.Lock()
	defer e.relay.mu.Unlock()
	if len(e.relay.images) != 0 {
		t.Fatalf("kept %d photos the menu does not name", len(e.relay.images))
	}
}
