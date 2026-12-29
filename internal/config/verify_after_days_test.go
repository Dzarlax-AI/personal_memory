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
