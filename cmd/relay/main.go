// Command relay runs the QR ordering relay: one listener on the tailnet for
// the POS, one for customers.
//
//	relay -config relay.json
package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/snopan/qr/internal/config"
	"github.com/snopan/qr/internal/relay"
	"github.com/snopan/qr/internal/tables"
	"github.com/snopan/qr/web"
)

func main() {
	path := flag.String("config", "relay.json", "config file")
	flag.Parse()
	if err := run(*path); err != nil {
		log.Fatal(err)
	}
}

func run(path string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	secret, err := config.ReadSecret(cfg.POS.SecretFile)
	if err != nil {
		return err
	}
	signer, err := tables.LoadSigner(cfg.TableKeyFile)
	if err != nil {
		return err
	}
	var page fs.FS = web.Page
	if cfg.Web != "" {
		page = os.DirFS(cfg.Web)
	}
	r := relay.New(relay.Options{
		Secret: secret, Signer: signer, Limits: cfg.Limits,
		ClientIPHeader: cfg.Public.ClientIPHeader, Web: page,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.Sweep()
			}
		}
	}()

	servers := []*http.Server{
		{Addr: cfg.POS.Listen, Handler: r.POSHandler(), ReadHeaderTimeout: 10 * time.Second},
		{
			Addr: cfg.Public.Listen, Handler: r.PublicHandler(),
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
			// Long enough for GET /api/orders/{id}?wait=25.
			WriteTimeout: 40 * time.Second, IdleTimeout: 2 * time.Minute,
		},
	}
	errs := make(chan error, len(servers))
	for _, srv := range servers {
		log.Printf("listening on %s", srv.Addr)
		go func() { errs <- srv.ListenAndServe() }()
	}
	select {
	case err = <-errs:
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		srv.Shutdown(shutdown)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
