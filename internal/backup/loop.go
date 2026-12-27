package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

// maxListFailures bounds how often the startup age lookup is retried. The age only
// avoids a redundant snapshot, so an unreadable list must not block backups.
const maxListFailures = 3

// maxRetryDelay bounds how long a failed backup waits for its next attempt.
const maxRetryDelay = 15 * time.Minute

type Loop struct {
	qdrant        *qdrant.Client
	interval      time.Duration
	keepSnapshots int
}

func NewLoop(qc *qdrant.Client, interval time.Duration, keepSnapshots int) *Loop {
	return &Loop{
		qdrant:        qc,
		interval:      interval,
		keepSnapshots: keepSnapshots,
	}
}

// Run starts the backup loop. Blocks until ctx is cancelled.
//
// The first backup is due one interval after the newest existing snapshot, or
// immediately when there is none. Restarts therefore neither postpone backups
// indefinitely nor create an extra snapshot each time.
func (l *Loop) Run(ctx context.Context) {
	slog.Info("backup loop started", "interval", l.interval, "keep_snapshots", l.keepSnapshots)
	timer := time.NewTimer(0)
	defer timer.Stop()

	scheduled, listFailures := false, 0
	for {
		select {
		case <-ctx.Done():
			slog.Info("backup loop stopped")
			return
		case <-timer.C:
		}
		if !scheduled {
			wait, err := l.untilDue(ctx)
			if err != nil {
				listFailures++
				slog.Error("backup: list existing snapshots failed", "attempt", listFailures, "error", err)
				if listFailures < maxListFailures {
					timer.Reset(l.retryDelay())
					continue
				}
				slog.Warn("backup: snapshot age unknown; creating a snapshot anyway")
			}
			scheduled = true
			if wait > 0 {
				slog.Info("backup: recent snapshot found", "next_backup_in", wait.Round(time.Second))
				timer.Reset(wait)
				continue
			}
		}
		created, err := l.backup(ctx)
		if err != nil {
			slog.Error("backup failed", "snapshot_created", created, "error", err)
		}
		if created {
			timer.Reset(l.interval)
		} else {
			timer.Reset(l.retryDelay())
		}
	}
}

func (l *Loop) untilDue(ctx context.Context) (time.Duration, error) {
	latest, found, err := l.qdrant.LatestSnapshotTime(ctx)
	if err != nil || !found {
		return 0, err
	}
	// A timestamp in the future means clock skew; never wait more than one interval.
	return min(l.interval-time.Since(latest), l.interval), nil
}

func (l *Loop) retryDelay() time.Duration {
	return min(l.interval, maxRetryDelay)
}

// DoBackup creates one snapshot and prunes snapshots beyond the retention
// limit. It returns all prune failures so callers and tests can observe them.
func (l *Loop) DoBackup(ctx context.Context) error {
	_, err := l.backup(ctx)
	return err
}

// backup also reports whether the snapshot itself was created, so a pruning
// failure does not trigger an early retry that would add yet another snapshot.
func (l *Loop) backup(ctx context.Context) (created bool, err error) {
	name, err := l.qdrant.CreateSnapshot(ctx)
	if err != nil {
		return false, fmt.Errorf("create snapshot: %w", err)
	}
	slog.Info("backup: snapshot created", "name", name)

	// Prune old snapshots.
	snapshots, err := l.qdrant.ListSnapshots(ctx)
	if err != nil {
		return true, fmt.Errorf("list snapshots: %w", err)
	}

	if len(snapshots) <= l.keepSnapshots {
		return true, nil
	}

	// Sort alphabetically (snapshot names include timestamps).
	sort.Strings(snapshots)
	toDelete := snapshots[:len(snapshots)-l.keepSnapshots]
	var pruneErrors []error
	for _, s := range toDelete {
		if err := l.qdrant.DeleteSnapshot(ctx, s); err != nil {
			slog.Error("backup: delete snapshot failed", "name", s, "error", err)
			pruneErrors = append(pruneErrors, fmt.Errorf("delete snapshot %q: %w", s, err))
		} else {
			slog.Info("backup: pruned snapshot", "name", s)
		}
	}
	return true, errors.Join(pruneErrors...)
}
