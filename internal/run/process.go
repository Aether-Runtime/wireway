package run

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"

	"github.com/Aether-Runtime/wireway/internal/config"
)

type IO struct {
	In       io.Reader
	Out, Err io.Writer
	PID      func(int)
	OnStart  func() int
}

func execute(ctx context.Context, c config.Config, dir string, env []string, cmd Command, pipes IO) int {
	if ctx.Err() != nil {
		return 124
	}
	p := exec.Command(c.Shell, "-c", cmd.Source)
	p.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.Dir = dir
	p.Env = append(env, cmd.Env...)
	p.Stdin = pipes.In
	p.Stdout = pipes.Out
	p.Stderr = pipes.Err
	if err := p.Start(); err != nil {
		fmt.Fprintln(pipes.Err, err)
		return 127
	}
	pid := p.Process.Pid
	if pipes.PID != nil {
		pipes.PID(pid)
		defer pipes.PID(0)
	}

	done := make(chan error, 1)
	go func() { done <- p.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0
		}
		if code := p.ProcessState.ExitCode(); code >= 0 {
			return code
		}
		status := p.ProcessState.Sys().(syscall.WaitStatus)
		return 128 + int(status.Signal())
	case <-ctx.Done():
		stopGroup(pid, done)
		return 124
	}
}

func stopGroup(pid int, done <-chan error) {
	syscall.Kill(-pid, syscall.SIGTERM)
	grace := time.NewTimer(10 * time.Second)
	defer grace.Stop()
	select {
	case <-done:
		if syscall.Kill(-pid, 0) == nil {
			tick := time.NewTicker(25 * time.Millisecond)
			defer tick.Stop()
			for syscall.Kill(-pid, 0) == nil {
				select {
				case <-grace.C:
					syscall.Kill(-pid, syscall.SIGKILL)
					return
				case <-tick.C:
				}
			}
		}
	case <-grace.C:
		syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
}
