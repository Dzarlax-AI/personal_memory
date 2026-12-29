package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestEnvNamespaceDays(t *testing.T) {
	const key = "VERIFY_PERMANENT_AFTER_DAYS"
	for value, want := range map[string]map[string]int{
		"":                         nil,
		"  ":                       nil,
		"work=90":                  {"work": 90},
		" work = 90 , tech=180":    {"work": 90, "tech": 180},
		"team=a=3650,job-search=1": {"team=a": 3650, "job-search": 1},
	} {
		t.Setenv(key, value)
		got, err := envNamespaceDays(key)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"work", "=90", "work=", "work=0", "work=-1", "work=3651", "work=1.5", "work=90,", "work=90,work=30"} {
		t.Setenv(key, value)
		if got, err := envNamespaceDays(key); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%q: got %v, %v", value, got, err)
		}
	}
}

func TestLoadFactPeriods(t *testing.T) {
	t.Setenv("API_KEY", "test")
	for _, key := range []string{"OAUTH_ENABLED", "ENABLE_VIZ", "ENABLE_RAG", "VERIFY_AFTER_DAYS", "VERIFY_PERMANENT_AFTER_DAYS", "TEMPORARY_FACT_DAYS"} {
		t.Setenv(key, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VerifyAfterDays != nil || cfg.VerifyPermanentAfterDays != nil || cfg.TemporaryFactDays != 90 {
		t.Errorf("defaults = %v, %v, %d", cfg.VerifyAfterDays, cfg.VerifyPermanentAfterDays, cfg.TemporaryFactDays)
	}

	t.Setenv("VERIFY_AFTER_DAYS", "work=90")
	if cfg, err = Load(); err != nil || cfg.VerifyPermanentAfterDays != nil {
		t.Errorf("permanent periods follow the ordinary ones: %v, %v", cfg, err)
	}
	t.Setenv("VERIFY_PERMANENT_AFTER_DAYS", "tech=180")
	for value, want := range map[string]int{"1": 1, "3650": 3650} {
		t.Setenv("TEMPORARY_FACT_DAYS", value)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.TemporaryFactDays != want || !reflect.DeepEqual(cfg.VerifyAfterDays, map[string]int{"work": 90}) || !reflect.DeepEqual(cfg.VerifyPermanentAfterDays, map[string]int{"tech": 180}) {
			t.Errorf("%s: got %d, %v, %v", value, cfg.TemporaryFactDays, cfg.VerifyAfterDays, cfg.VerifyPermanentAfterDays)
		}
	}
	for _, value := range []string{"0", "-1", "3651", "month"} {
		t.Setenv("TEMPORARY_FACT_DAYS", value)
		if _, err := Load(); err == nil {
			t.Errorf("TEMPORARY_FACT_DAYS=%s was accepted", value)
		}
	}
}
