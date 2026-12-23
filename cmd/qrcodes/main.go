// Command qrcodes writes a signed QR code per table, as SVG files plus a
// sheet to print.
//
//	qrcodes -key table.key -url https://firsttaste.com.au/order -out codes A1 A2 B1
//	qrcodes -key table.key -url https://firsttaste.com.au/order -out codes -floor ../pos/deploy/pos.json
//
// -floor reads the table ids from the POS's pos.json.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/snopan/qr/internal/tables"
	"rsc.io/qr"
)

func main() {
	key := flag.String("key", "table.key", "hex key file the relay signs tables with")
	base := flag.String("url", "https://firsttaste.com.au/order", "the customer page's address")
	out := flag.String("out", "qrcodes", "folder to write into")
	floor := flag.String("floor", "", "pos.json to read table ids from")
	flag.Parse()
	if err := run(*key, *base, *out, *floor, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func run(keyPath, base, out, floor string, ids []string) error {
	if base == "" {
		return errors.New("-url is required")
	}
	if floor != "" {
		more, err := floorTables(floor)
		if err != nil {
			return err
		}
		ids = append(ids, more...)
	}
	if len(ids) == 0 {
		return errors.New("name some tables, or give -floor")
	}
	signer, err := tables.LoadSigner(keyPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	var sheet strings.Builder
	sheet.WriteString(`<!DOCTYPE html><meta charset="utf-8"><title>Table QR codes</title>
<style>body{font-family:sans-serif}.code{display:inline-block;width:6cm;margin:.5cm;text-align:center;break-inside:avoid}.code img{width:100%}</style>
`)
	for _, id := range ids {
		link := strings.TrimRight(base, "/") + "/?t=" + url.QueryEscape(signer.Token(id))
		svg, err := qrSVG(link)
		if err != nil {
			return fmt.Errorf("table %s: %w", id, err)
		}
		name := "table-" + safe(id) + ".svg"
		if err := os.WriteFile(filepath.Join(out, name), []byte(svg), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(&sheet, `<div class="code"><img src="%s"><h2>桌 Table %s</h2><p>扫码点餐 · Scan to order</p></div>`+"\n",
			name, html.EscapeString(id))
		fmt.Printf("%s\t%s\n", id, link)
	}
	return os.WriteFile(filepath.Join(out, "sheet.html"), []byte(sheet.String()), 0o644)
}

// floorTables reads the table ids from the "floor" in the POS's pos.json.
func floorTables(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Floor struct {
			Sections []struct {
				Groups []struct {
					Tables []string `json:"tables"`
				} `json:"groups"`
			} `json:"sections"`
		} `json:"floor"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var ids []string
	for _, s := range cfg.Floor.Sections {
		for _, g := range s.Groups {
			ids = append(ids, g.Tables...)
		}
	}
	return ids, nil
}

// safe keeps a table id usable as a file name.
func safe(id string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r == '.' {
			return '_'
		}
		return r
	}, id)
}

// qrSVG draws the code as one path of unit squares, with the 4-module quiet
// zone scanners need.
func qrSVG(text string) (string, error) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	const quiet = 4
	size := code.Size + 2*quiet
	var path strings.Builder
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				fmt.Fprintf(&path, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path d="%s" fill="#000"/></svg>`,
		size, size, size, size, path.String()), nil
}
