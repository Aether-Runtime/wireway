package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/store"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

type Daemon struct {
	ctx      context.Context
	tasks    sync.WaitGroup
	mu       sync.Mutex
	reloadMu sync.Mutex
	db       *store.Store

	cfg         config.Config
	secrets     map[string]string
	triggers    []trigger.Trigger
	red         map[string]string
	configError string
	configHash  string
	invalid     map[string]bool

	stream     string
	streamKey  string
	stopStream context.CancelFunc
	local      LocalSource

	active             map[string]*activeRun
	checkedForDispatch map[string]bool
	waitingFor         waitGraph
	stdin              map[string]*os.File
	directories        run.Directories
}

func Serve(parent context.Context, local LocalSource) error {
	state := config.State()
	lock, err := lockState(state)
	if err != nil {
		return err
	}
	defer lock.Close()
	journal := filepath.Join(state, "wireway.db")
	db, err := store.Open(journal)
	if err != nil {
		return err
	}
	defer db.Close()
	listener, err := listen(config.Socket())
	if err != nil {
		return err
	}
	defer listener.Close()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	daemon := &Daemon{
		db: db, ctx: ctx, local: local,
		active:             make(map[string]*activeRun),
		checkedForDispatch: make(map[string]bool),
		waitingFor:         make(waitGraph),
		stdin:              make(map[string]*os.File),
	}
	if err := daemon.restore(); err != nil {
		return fmt.Errorf("journal %s: %w", journal, err)
	}
	daemon.mu.Lock()
	fmt.Fprintf(os.Stderr, "wireway: daemon listening on %s (stream=%s, triggers=%d)\n", config.Socket(), daemon.stream, len(daemon.triggers))
	daemon.mu.Unlock()
	daemon.tasks.Go(daemon.maintain)
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	err = daemon.accept(listener)
	cancel()
	daemon.tasks.Wait()
	return err
}

func lockState(state string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Join(state, "runs"), 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(state, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("daemon already running: %w", err)
	}
	return lock, nil
}

func listen(path string) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func (d *Daemon) accept(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if d.ctx.Err() != nil {
				return nil
			}
			return err
		}
		d.tasks.Go(func() {
			defer conn.Close()
			d.handle(conn)
		})
	}
}

func (d *Daemon) restore() error {
	var journalErr error
	d.mu.Lock()
	d.db.Atomic(func() {
		if journalErr = d.upgradeSubscriptions(); journalErr == nil {
			journalErr = d.db.CheckRuns()
		}
	})
	d.mu.Unlock()
	if journalErr != nil {
		return journalErr
	}
	d.reload(false)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.db.Atomic(func() {
		for _, job := range d.db.Interrupted() {
			if job.PID > 0 && ownsProcess(job) {
				syscall.Kill(-job.PID, syscall.SIGKILL)
			}
			d.finish(&job, run.Result{Status: "lost", Code: 75, Reason: "lost"})
		}
		d.expire()
		d.schedules(time.Now())
	})
	d.dispatch()
	for _, job := range d.db.Queued() {
		if !job.ReadyAt.IsZero() {
			d.scheduleDispatch(job.ReadyAt)
		}
	}
	return nil
}

func (d *Daemon) maintain() {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	nextExpiry := time.Now().Add(time.Hour)
	for {
		select {
		case <-d.ctx.Done():
			return
		case now := <-ticker.C:
			d.reload(false)
			d.mu.Lock()
			d.db.Atomic(func() {
				d.schedules(now)
				if now.After(nextExpiry) {
					d.expire()
					nextExpiry = now.Add(time.Hour)
				}
			})
			d.dispatch()
			d.mu.Unlock()
		}
	}
}

func (d *Daemon) expire() {
	for _, id := range d.db.Expire() {
		if strings.HasPrefix(id, "run_") && !strings.Contains(id, "/") {
			os.RemoveAll(filepath.Dir(output(id, "stdout")))
		}
	}
}

func ownsProcess(j run.Job) bool {
	env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", j.PID))
	if err != nil {
		return false
	}
	for _, v := range bytes.Split(env, []byte{0}) {
		if string(v) == "WIREWAY_RUN="+j.ID {
			return true
		}
	}
	return false
}
