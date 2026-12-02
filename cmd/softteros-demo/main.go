// softteros-demo exposes bounded synthetic enquiry operations, never provisioning.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/bkasdk77-cmd/SoftterOs/internal/demo"
	enquirypg "github.com/bkasdk77-cmd/SoftterOs/internal/modules/enquiries/postgres"
	pg "github.com/bkasdk77-cmd/SoftterOs/internal/platform/postgres"
)

func run() error {
	configPath := flag.String("config", "", "private run configuration path")
	synthetic := flag.Bool("synthetic-demo", false, "explicit synthetic-only opt-in")
	flag.Parse()
	if !*synthetic || *configPath == "" || flag.NArg() != 0 || os.Getuid() == 0 {
		return demo.ErrConfiguration
	}
	c, err := demo.ReadConfig(*configPath)
	if err != nil {
		return err
	}
	dbConfig, err := c.DatabaseConfig()
	if err != nil {
		return err
	}
	sessions, err := demo.NewSessions(c)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	db, err := pg.Open(ctx, dbConfig)
	if err != nil {
		return demo.ErrConfiguration
	}
	defer db.Close(context.Background()) // Close applies its own finite cleanup budget.
	if err = demo.VerifyRuntime(ctx, db, c); err != nil {
		return demo.ErrConfiguration
	}
	reader, err := enquirypg.NewIntakeReader(db, sessions)
	if err != nil {
		return demo.ErrConfiguration
	}
	key, err := demo.ReadCreationKey(c.CreationKeyFile)
	if err != nil {
		return err
	}
	creator, err := enquirypg.NewFirstCreator(db, sessions, key, demo.NewCreationID)
	clear(key)
	if err != nil {
		return demo.ErrConfiguration
	}
	if filepath.Clean(c.ReviewKeyFile) == filepath.Clean(c.CreationKeyFile) {
		return demo.ErrConfiguration
	}
	reviewKey, err := demo.ReadCreationKey(c.ReviewKeyFile) // Same private-file checks; distinct run key.
	if err != nil {
		return err
	}
	reviewer, err := enquirypg.NewReviewStarter(db, sessions, reviewKey, demo.NewCreationID)
	clear(reviewKey)
	if err != nil {
		return demo.ErrConfiguration
	}
	assigned, err := enquirypg.NewAssignedReader(db, sessions)
	if err != nil {
		return demo.ErrConfiguration
	}
	handler, err := demo.NewHTTPHandler(sessions, reader, creator, reviewer, assigned, c.StaticDir, func(category, id string) { log.Printf("demo category=%s request=%s", category, id) })
	if err != nil {
		return err
	}
	origin, _ := url.Parse(c.Origin)
	listener, err := net.Listen("tcp4", origin.Host)
	if err != nil {
		return errors.New("demo loopback listener unavailable")
	}
	defer listener.Close()
	server := demo.Server(origin.Host, handler)
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	server.ErrorLog = log.New(io.Discard, "", 0)
	ready, err := os.OpenFile(filepath.Join(filepath.Dir(*configPath), "http-ready.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("demo readiness record unavailable")
	}
	err = json.NewEncoder(ready).Encode(struct {
		PID    int    `json:"pid"`
		Origin string `json:"origin"`
	}{os.Getpid(), c.Origin})
	closeErr := ready.Close()
	if err != nil || closeErr != nil {
		return errors.New("demo readiness record unavailable")
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	fmt.Println("Synthetic intake demo ready at", c.Origin)
	select {
	case err = <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.New("demo HTTP server failed")
		}
	case <-ctx.Done():
		cleanup, release := context.WithTimeout(context.Background(), 12*time.Second)
		defer release()
		if err = server.Shutdown(cleanup); err != nil {
			_ = server.Close()
			return errors.New("demo HTTP shutdown incomplete")
		}
		<-done
	}
	if err = db.Close(context.Background()); err != nil {
		return errors.New("demo database cleanup incomplete")
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
