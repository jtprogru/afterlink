package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/web"
)

func serve(ctx context.Context, o options, out io.Writer, timeout time.Duration, build func(string) (http.Handler, error), runWorker func(context.Context) error) error {
	host := "127.0.0.1:" + strconv.Itoa(o.port)
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp4", host)
	if err != nil {
		return atStage("listen", err)
	}
	defer func() { _ = ln.Close() }()
	host = ln.Addr().String()
	handler, err := build(host)
	if err != nil {
		return atStage("build", err)
	}
	address := "http://" + host
	l := logging.From(ctx).With("component", "server")
	if !o.jsonLogs {
		_, _ = fmt.Fprintln(out, "Afterlink: "+address)
	} else {
		l = l.With("address", address)
		if o.port == 0 && !l.Enabled(ctx, slog.LevelInfo) {
			// The ephemeral port is a command result even when INFO is filtered.
			r := slog.NewRecord(time.Now(), slog.LevelInfo, "Адрес сервера", 0)
			r.Add("event", "server.address")
			_ = l.Handler().Handle(ctx, r)
		}
	}
	if o.resumed > 0 {
		l = l.With("cleanups_resumed", o.resumed)
	}
	l.Info("Сервер принимает запросы", "event", "server.ready", "version", version, "worker", o.worker, "ui", web.UIMode())
	requests, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	var connections sync.WaitGroup
	srv := &http.Server{
		Handler: web.ObserveHTTP(handler), ErrorLog: log.New(io.Discard, "", 0),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: timeout + 45*time.Second, IdleTimeout: time.Minute,
		MaxHeaderBytes: 32 << 10,
		BaseContext:    func(net.Listener) context.Context { return requests },
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				connections.Add(1)
			case http.StateClosed, http.StateHijacked:
				connections.Done()
			}
		},
	}
	life, stop := context.WithCancel(ctx)
	defer stop()
	httpDone := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		httpDone <- err
		stop()
	}()
	var workDone chan error
	if o.worker {
		workDone = make(chan error, 1)
		go func() {
			err := runWorker(life)
			if life.Err() != nil && onlyCancellation(err) {
				err = nil
			}
			workDone <- err
			stop()
		}()
	}
	<-life.Done()
	// Shutdown должен успеть заметить истечение ReadHeaderTimeout у соединений без запроса.
	grace, cancel := context.WithTimeout(context.Background(), srv.ReadHeaderTimeout+2*time.Second)
	defer cancel()
	shutdown := srv.Shutdown(grace)
	if shutdown != nil {
		abort()
		shutdown = errors.Join(shutdown, srv.Close())
	}
	// Close drops sockets, but handlers can still be unwinding SQL transactions.
	serveErr := <-httpDone
	connections.Wait()
	if workDone != nil {
		err = <-workDone
	}
	return errors.Join(serveErr, err, shutdown)
}
