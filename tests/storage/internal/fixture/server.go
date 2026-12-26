// Package fixture is restricted to the disposable loopback storage pair.
package fixture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

func Serve(ctx context.Context, build func(string) (http.Handler, error)) error {
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("не удалось открыть локальный порт")
	}
	defer func() { _ = ln.Close() }()
	host := ln.Addr().String()
	handler, err := build(host)
	if err != nil {
		return errors.New("не удалось подготовить интерфейс")
	}
	// One pinned pgx session: a second browser request must wait until the first releases it.
	slot := make(chan struct{}, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: time.Minute,
		MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case slot <- struct{}{}:
				defer func() { <-slot }()
			case <-r.Context().Done():
				return
			}
			// An interrupted browser navigation must not invalidate the pinned pgx connection.
			request, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			handler.ServeHTTP(w, r.WithContext(request))
		}),
	}
	defer func() {
		_ = srv.Close()
		slot <- struct{}{} // дождаться освобождения сессии перед conn.Close
	}()
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ln) }()
	if _, err := fmt.Fprintln(os.Stdout, "http://"+host); err != nil {
		return errors.New("не удалось вывести адрес")
	}
	select {
	case <-done:
		return errors.New("сервер просмотра остановлен")
	case <-ctx.Done():
		grace, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(grace); err != nil {
			return errors.New("сервер не успел завершить запросы")
		}
		<-done
		return nil
	}
}
