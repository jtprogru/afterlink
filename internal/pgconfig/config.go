// Package pgconfig проверяет локальную пару PostgreSQL и RustFS до подключения.
package pgconfig

import (
	"errors"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/rustfs"
)

var ErrSettings = errors.New("проверьте параметры подключения к PostgreSQL и RustFS")

// Config defaults to read-only. Only the application role can request write access.
func Config(role string, writable bool) (*pgx.ConnConfig, *rustfs.Client, error) {
	installation := os.Getenv("AFTERLINK_INSTALLATION")
	port, endpoint := os.Getenv("PGPORT"), os.Getenv("AWS_ENDPOINT_URL_S3")
	database, bucket := "afterlink_slice", "afterlink-slice"
	switch installation {
	case "compose":
		database, bucket = "afterlink_test", "afterlink-test"
		if port != "15432" || endpoint != "http://127.0.0.1:19000" || os.Getenv("AWS_REGION") != "us-east-1" {
			return nil, nil, ErrSettings
		}
	case "":
		addr, err := netip.ParseAddrPort(strings.TrimPrefix(endpoint, "http://"))
		if err != nil || addr.Port() == 19000 || port == "" || strings.Contains(port, ",") {
			return nil, nil, ErrSettings
		}
	default:
		return nil, nil, ErrSettings
	}
	reader := role == "afterlink_auditor" || installation == "" && role == "afterlink_reader"
	if role != "afterlink" && (!reader || writable) || os.Getenv("PGUSER") != role || os.Getenv("PGDATABASE") != database ||
		os.Getenv("PGSERVICE") != "" || os.Getenv("PGPASSWORD") == "" || os.Getenv("PGHOST") != "127.0.0.1" || os.Getenv("S3_BUCKET") != bucket {
		return nil, nil, ErrSettings
	}
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil || cfg.Host != "127.0.0.1" || (cfg.Port == 15432) != (installation == "compose") || len(cfg.Fallbacks) != 0 || cfg.Database != database || cfg.User != role {
		return nil, nil, ErrSettings
	}
	cfg.RuntimeParams = map[string]string{"default_transaction_read_only": "on", "search_path": "pg_catalog"}
	if writable {
		cfg.RuntimeParams["default_transaction_read_only"] = "off"
	}
	cfg.ConnectTimeout = 5 * time.Second
	objects, err := rustfs.New(endpoint, bucket, os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return nil, nil, ErrSettings
	}
	return cfg, objects, nil
}
