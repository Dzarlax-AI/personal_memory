package backup

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

func TestDoBackupSurfacesSnapshotErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
		keep    int
	}{
		{
			name: "create", want: "create snapshot", keep: 1,
			handler: func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusBadGateway) },
		},
		{
			name: "list", want: "list snapshots", keep: 1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					_, _ = w.Write([]byte(`{"status":"ok","result":{"name":"new"}}`))
					return
				}
				http.Error(w, "down", http.StatusServiceUnavailable)
			},
		},
		{
			name: "delete", want: `delete snapshot "001-old"`, keep: 1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost:
					_, _ = w.Write([]byte(`{"status":"ok","result":{"name":"new"}}`))
				case http.MethodGet:
					_, _ = w.Write([]byte(`{"result":[{"name":"001-old"},{"name":"002-new"}]}`))
				case http.MethodDelete:
					http.Error(w, "cannot delete", http.StatusInternalServerError)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(tt.handler)
			defer ts.Close()
			loop := NewLoop(qdrant.NewClient(ts.URL, "memory"), time.Hour, tt.keep)
			err := loop.DoBackup(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("DoBackup error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestRunSchedulesFromExistingSnapshots(t *testing.T) {
	at := func(age time.Duration) string {
		return `[{"name":"s","creation_time":"` + time.Now().UTC().Add(-age).Format("2006-01-02T15:04:05") + `"}]`
	}
	for _, tt := range []struct {
		name, snapshots string
		want            bool
	}{
		{name: "none", snapshots: `[]`, want: true},
		{name: "stale", snapshots: at(48 * time.Hour), want: true},
		{name: "unknown time", snapshots: `[{"name":"s","creation_time":null}]`, want: true},
		{name: "recent", snapshots: at(time.Hour), want: false},
		{name: "clock skew", snapshots: at(-time.Hour), want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			created := make(chan struct{}, 10)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					created <- struct{}{}
					_, _ = w.Write([]byte(`{"status":"ok","result":{"name":"new"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"result":` + tt.snapshots + `}`))
			}))
			defer ts.Close()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				NewLoop(qdrant.NewClient(ts.URL, "memory"), 24*time.Hour, 7).Run(ctx)
			}()
			wait := 200 * time.Millisecond
			if tt.want {
				wait = 5 * time.Second
			}
			got := false
			select {
			case <-created:
				got = true
			case <-time.After(wait):
			}
			cancel()
			<-done
			if got != tt.want || len(created) != 0 {
				t.Fatalf("startup snapshot = %v (extra %d), want %v", got, len(created), tt.want)
			}
		})
	}
}

func TestRunBacksUpWhenSnapshotListStaysBroken(t *testing.T) {
	var lists atomic.Int64
	created := make(chan int, 100)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			created <- int(lists.Load())
			_, _ = w.Write([]byte(`{"status":"ok","result":{"name":"new"}}`))
			return
		}
		lists.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer ts.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewLoop(qdrant.NewClient(ts.URL, "memory"), 10*time.Millisecond, 7).Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	select {
	case attempts := <-created:
		if attempts != maxListFailures {
			t.Fatalf("snapshot created after %d list attempts, want %d", attempts, maxListFailures)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("broken snapshot list blocked backup creation")
	}
}

func TestUntilDueUsesSnapshotAge(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":[{"name":"s","creation_time":"` + time.Now().UTC().Add(-20*time.Hour).Format("2006-01-02T15:04:05") + `"}]}`))
	}))
	defer ts.Close()
	wait, err := NewLoop(qdrant.NewClient(ts.URL, "memory"), 24*time.Hour, 7).untilDue(context.Background())
	if err != nil || wait < 3*time.Hour+59*time.Minute || wait > 4*time.Hour {
		t.Fatalf("wait = %v err = %v, want about 4h", wait, err)
	}
}
