package serverrt

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/baibeicha/trecta/internal/auditlog"
	"github.com/baibeicha/trectacore"
)

type auditBridge struct {
	opts auditlog.Options

	mu     sync.Mutex
	writer *auditlog.Writer
	cancel context.CancelFunc
	done   chan struct{}
}

func newAuditBridge(opts Options, log *slog.Logger) *auditBridge {
	if log == nil {
		log = slog.Default()
	}
	if opts.AuditDisabled {
		return &auditBridge{
			opts: auditlog.Options{
				Enabled: false,
				Logger:  log,
			},
		}
	}

	dir := strings.TrimSpace(opts.AuditDir)
	if dir == "" {
		if sd := strings.TrimSpace(opts.PanelStateDir); sd != "" {
			dir = filepath.Join(sd, "audit")
		}
	}
	if dir == "" {
		// Library callers without PanelStateDir or AuditDir don't implicitly write to host state.
		// trecta-server CLI always configures an explicit or default /var/lib/trecta/audit path.
		return &auditBridge{
			opts: auditlog.Options{
				Enabled: false,
				Logger:  log,
			},
		}
	}

	auditOpts := auditlog.DefaultOptions(opts.PanelStateDir)
	auditOpts.Dir = dir
	auditOpts.Logger = log
	if opts.AuditRetentionDays > 0 {
		auditOpts.RetentionDays = opts.AuditRetentionDays
	}
	if opts.AuditMaxBytes > 0 {
		auditOpts.MaxBytes = opts.AuditMaxBytes
	}

	return &auditBridge{opts: auditOpts}
}

func (b *auditBridge) start(engine *trectacore.Engine, cfg *trectacore.Config) error {
	if b == nil || !b.opts.Enabled || engine == nil {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writer != nil {
		return nil
	}

	w, err := auditlog.NewWriter(b.opts)
	if err != nil {
		return err
	}

	if cfg != nil {
		seed := seedUsersFromConfig(cfg)
		if len(seed) > 0 {
			w.UpdateUsers(seed)
		}
	}

	evCtx, cancel := context.WithCancel(context.Background())
	queueCap := b.opts.QueueSize
	if queueCap <= 0 {
		queueCap = auditlog.DefaultQueueSize
	}
	ch := engine.SubscribeEventsBuffered(evCtx, queueCap)
	done := make(chan struct{})

	go func() {
		defer close(done)
		for ev := range ch {
			w.Submit(ev)
		}
	}()

	b.writer = w
	b.cancel = cancel
	b.done = done
	if b.opts.Logger != nil {
		b.opts.Logger.Info("auditlog: enabled",
			"dir", b.opts.Dir,
			"retention_days", b.opts.RetentionDays,
			"max_bytes", b.opts.MaxBytes,
		)
	}
	return nil
}

func (b *auditBridge) stop(ctx context.Context) error {
	if b == nil || !b.opts.Enabled {
		return nil
	}

	b.mu.Lock()
	w := b.writer
	cancel := b.cancel
	done := b.done
	b.writer = nil
	b.cancel = nil
	b.done = nil
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	if w != nil {
		return w.Close(ctx)
	}
	return nil
}

func (b *auditBridge) flush(ctx context.Context) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	w := b.writer
	b.mu.Unlock()
	if w == nil {
		return nil
	}
	return w.Flush(ctx)
}

func (b *auditBridge) updateUsers(users []SyncUserEntry) {
	if b == nil {
		return
	}
	b.mu.Lock()
	w := b.writer
	b.mu.Unlock()
	if w == nil {
		return
	}
	mappings := make([]auditlog.UserMapping, 0, len(users))
	for _, u := range users {
		id := strings.TrimSpace(u.ID)
		if id == "" {
			continue
		}
		mappings = append(mappings, auditlog.UserMapping{
			ID:       id,
			Username: u.Username,
		})
	}
	w.UpdateUsers(mappings)
}

func (b *auditBridge) stats() auditlog.WriterStats {
	if b == nil {
		return auditlog.WriterStats{}
	}
	b.mu.Lock()
	w := b.writer
	b.mu.Unlock()
	if w == nil {
		return auditlog.WriterStats{
			Enabled: b.opts.Enabled,
			Dir:     b.opts.Dir,
		}
	}
	return w.Stats()
}

func seedUsersFromConfig(cfg *trectacore.Config) []auditlog.UserMapping {
	if cfg == nil {
		return nil
	}
	seen := make(map[string]string)
	for _, l := range cfg.Listeners {
		for _, u := range l.Users {
			id := strings.TrimSpace(u.ID)
			if id == "" {
				continue
			}
			name := strings.TrimSpace(u.Username)
			if name == "" {
				name = id
			}
			seen[id] = name
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]auditlog.UserMapping, 0, len(seen))
	for id, name := range seen {
		out = append(out, auditlog.UserMapping{ID: id, Username: name})
	}
	return out
}

// AuditStats returns the live status and counters of the node's binary audit writer.
func (r *Runner) AuditStats() auditlog.WriterStats {
	if r == nil || r.audit == nil {
		return auditlog.WriterStats{}
	}
	return r.audit.stats()
}

// FlushAudit forces any buffered audit records onto disk immediately.
func (r *Runner) FlushAudit(ctx context.Context) error {
	if r == nil || r.audit == nil {
		return nil
	}
	return r.audit.flush(ctx)
}
