package pgconfig

import "testing"

func TestConfigInstallations(t *testing.T) {
	for key, value := range map[string]string{
		"PGHOST": "127.0.0.1", "PGPASSWORD": "synthetic", "PGSERVICE": "",
		"PGOPTIONS": "-c default_transaction_read_only=off", "PGAPPNAME": "other",
		"AWS_ACCESS_KEY_ID": "synthetic", "AWS_SECRET_ACCESS_KEY": "synthetic",
	} {
		t.Setenv(key, value)
	}
	compose := map[string]string{
		"AFTERLINK_INSTALLATION": "compose", "PGDATABASE": "afterlink_test", "PGPORT": "15432",
		"S3_BUCKET": "afterlink-test", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:19000",
	}
	slice := map[string]string{
		"AFTERLINK_INSTALLATION": "", "PGDATABASE": "afterlink_slice", "PGPORT": "34561",
		"S3_BUCKET": "afterlink-slice", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:34562",
	}
	for _, pair := range []struct {
		name, region    string
		settings, other map[string]string
	}{
		{"compose", "us-east-1", compose, slice},
		{"slice", "", slice, compose},
	} {
		t.Run(pair.name, func(t *testing.T) {
			t.Setenv("AWS_REGION", pair.region)
			for key, value := range pair.settings {
				t.Setenv(key, value)
			}
			for _, tc := range []struct {
				role           string
				write, allowed bool
			}{
				{"afterlink", true, true}, {"afterlink", false, true},
				{"afterlink_auditor", false, false}, {"afterlink_auditor", true, false},
				{"afterlink_reader", false, pair.name == "slice"}, {"afterlink_reader", true, false},
				{"other", false, false},
			} {
				t.Setenv("PGUSER", tc.role)
				cfg, bucket, err := Config(tc.role, tc.write)
				if !tc.allowed {
					if err != ErrSettings {
						t.Errorf("принята роль %s, запись=%t", tc.role, tc.write)
					}
					continue
				}
				readOnly := "on"
				if tc.write {
					readOnly = "off"
				}
				if err != nil || bucket == nil || cfg.Database != pair.settings["PGDATABASE"] || cfg.User != tc.role ||
					cfg.RuntimeParams["default_transaction_read_only"] != readOnly || cfg.RuntimeParams["search_path"] != "pg_catalog" || len(cfg.RuntimeParams) != 2 {
					t.Errorf("настройки роли %s, запись=%t: %v", tc.role, tc.write, err)
				}
			}
			t.Setenv("PGUSER", "afterlink")
			reject := func(key, value string) {
				t.Run(key+"="+value, func(t *testing.T) {
					t.Setenv(key, value)
					if _, _, err := Config("afterlink", true); err != ErrSettings {
						t.Fatal("приняты неверные настройки")
					}
				})
			}
			for key, value := range pair.other {
				reject(key, value)
			}
			reject("AFTERLINK_INSTALLATION", "unknown")
			reject("PGHOST", "localhost")
			reject("PGSERVICE", "other")
			reject("PGUSER", "afterlink_auditor")
			reject("PGPORT", "015432")
			reject("AWS_ENDPOINT_URL_S3", "http://127.0.0.1:019000")
			if pair.name == "compose" {
				reject("AWS_REGION", "")
				reject("AWS_REGION", "us-west-2")
			}
		})
	}
}
