package config

import (
	"reflect"
	"testing"
)

func TestParseVerifyAfterDays(t *testing.T) {
	for value, want := range map[string]map[string]int{
		"":                         nil,
		"  ":                       nil,
		"work=90":                  {"work": 90},
		" work = 90 , tech=180":    {"work": 90, "tech": 180},
		"team=a=3650,job-search=1": {"team=a": 3650, "job-search": 1},
	} {
		got, err := parseVerifyAfterDays(value)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"work", "=90", "work=", "work=0", "work=-1", "work=3651", "work=1.5", "work=90,", "work=90,work=30"} {
		if got, err := parseVerifyAfterDays(value); err == nil {
			t.Errorf("%q: accepted as %v", value, got)
		}
	}
}
