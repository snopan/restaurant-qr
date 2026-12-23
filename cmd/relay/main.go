// Command relay runs the QR ordering relay: one listener on the tailnet for
// the POS, one for customers.
//
//	relay -config relay.json
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/snopan/qr/internal/config"
	"github.com/snopan/qr/internal/relay"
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
	secret, err := cfg.POSSecret()
	if err != nil {
		return err
	}
	signer, err := cfg.TableSigner()
	if err != nil {
		return err
	}
	if len(cfg.Public.AllowOrigins) == 0 {
		log.Printf("config: public.allowOrigins is empty: browsers will refuse the API's answers to the ordering page")
	}
	r := relay.New(relay.Options{
		Secret: secret, Signer: signer, Limits: cfg.Limits,
		ClientIPHeader: cfg.Public.ClientIPHeader, AllowOrigins: cfg.Public.AllowOrigins,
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
