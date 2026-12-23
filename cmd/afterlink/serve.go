package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/internal/worker"
)

func serve(ctx context.Context, s *store.Store, c *httpclient.Client, o options, diag io.Writer) error {
	host := "127.0.0.1:" + strconv.Itoa(o.port)
	handler, err := web.New(s, c, host)
	if err != nil {
		return err
	}
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp4", host)
	if err != nil {
		_, _ = fmt.Fprintln(diag, "не удалось занять локальный порт")
		return err
	}
	requests, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	var connections sync.WaitGroup
	srv := &http.Server{
		Handler: handler, ErrorLog: log.New(io.Discard, "", 0),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: c.Policy.Timeout + 45*time.Second, IdleTimeout: time.Minute,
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
			err := worker.New(s, c).Run(life)
			if errors.Is(err, context.Canceled) && life.Err() != nil {
				err = nil
			}
			workDone <- err
			stop()
		}()
	}
	_, _ = fmt.Fprintln(diag, "Afterlink: http://"+host)
	<-life.Done()
	grace, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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
