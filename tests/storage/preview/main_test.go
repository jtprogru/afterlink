package main

import (
	"os"
	"testing"

	"github.com/jtprogru/afterlink/internal/pgconfig"
)

func TestPreviewConfig(t *testing.T) {
	good := map[string]string{
		"PGHOST": "127.0.0.1", "PGPORT": "34561", "PGUSER": "afterlink_reader",
		"PGDATABASE": "afterlink_slice", "PGPASSWORD": "synthetic", "PGSERVICE": "",
		"PGOPTIONS":           "-c default_transaction_read_only=off",
		"AWS_ENDPOINT_URL_S3": "http://127.0.0.1:34562", "S3_BUCKET": "afterlink-slice",
		"AWS_ACCESS_KEY_ID": "synthetic", "AWS_SECRET_ACCESS_KEY": "synthetic",
	}
	for key, value := range good {
		t.Setenv(key, value)
	}
	if _, _, err := pgconfig.Config("afterlink_reader", true); err == nil {
		t.Fatal("просмотр запросил запись")
	}
	cfg, _, err := pgconfig.Config("afterlink_reader", false)
	if err != nil || cfg.RuntimeParams["default_transaction_read_only"] != "on" || cfg.RuntimeParams["options"] != "" {
		t.Fatal("параметры подключения", err)
	}
	for _, tc := range []struct{ key, val string }{
		{"PGHOST", "example.org"}, {"PGHOST", "127.0.0.1,127.0.0.2"},
		{"PGPORT", "15432"}, {"PGPORT", "34561,15432"}, {"PGPORT", ""},
		{"PGUSER", "afterlink"}, {"PGDATABASE", "afterlink_test"}, {"PGPASSWORD", ""}, {"PGSERVICE", "other"},
		{"AWS_ENDPOINT_URL_S3", "http://example.org:9000"}, {"AWS_ENDPOINT_URL_S3", "http://127.0.0.1:19000"},
		{"S3_BUCKET", "afterlink-test"}, {"AWS_SECRET_ACCESS_KEY", ""}, {"AWS_ACCESS_KEY_ID", ""},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			if _, _, err := pgconfig.Config("afterlink_reader", false); err == nil {
				t.Fatal("принята посторонняя конфигурация", tc.key)
			}
		})
	}
	if os.Getenv("PGUSER") != "afterlink_reader" {
		t.Fatal("изменён клиент")
	}
}
