//go:build windows

package constellation

import (
	"context"
	"errors"
	"strings"

	"github.com/UserExistsError/conpty"
	"golang.org/x/sys/windows"
)

type conPTYTerminalProcess struct {
	process *conpty.ConPty
}

func startTerminalProcess(shell TerminalShellConfig) (terminalProcess, error) {
	commandLine := windows.ComposeCommandLine(shell.Command)
	options := []conpty.ConPtyOption{conpty.ConPtyDimensions(80, 24)}
	if cwd := strings.TrimSpace(shell.CWD); cwd != "" {
		options = append(options, conpty.ConPtyWorkDir(absolute(expandUser(cwd))))
	}
	process, err := conpty.Start(commandLine, options...)
	if err != nil {
		if errors.Is(err, conpty.ErrConPtyUnsupported) {
			return nil, errTerminalUnsupported
		}
		return nil, err
	}
	return &conPTYTerminalProcess{process: process}, nil
}

func (p *conPTYTerminalProcess) Read(data []byte) (int, error) {
	return p.process.Read(data)
}

func (p *conPTYTerminalProcess) Write(data []byte) (int, error) {
	return p.process.Write(data)
}

func (p *conPTYTerminalProcess) Resize(cols, rows int) error {
	return p.process.Resize(cols, rows)
}

func (p *conPTYTerminalProcess) Wait(ctx context.Context) (int, error) {
	code, err := p.process.Wait(ctx)
	return int(code), err
}

func (p *conPTYTerminalProcess) Close() error {
	return p.process.Close()
}

func (p *conPTYTerminalProcess) PID() int {
	return p.process.Pid()
}
