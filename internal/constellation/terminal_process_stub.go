//go:build !windows

package constellation

func startTerminalProcess(TerminalShellConfig) (terminalProcess, error) {
	return nil, errTerminalUnsupported
}
