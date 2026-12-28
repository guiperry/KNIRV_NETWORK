package main

import (
	"fmt"
	"os"

	"golang.org/x/term"
)

// bootKeyPassword holds the password collected by promptBootKeyPassword. It
// is passed into the container as ORACLE_KEY_PASSWORD to decrypt root.key
// (root node) or boot.key (bootnode) and enable the oracle service.
// Oracle only ever runs on root nodes, so this is a no-op there but harmless
// elsewhere — every other service starts regardless of whether it's set.
var bootKeyPassword string

// promptBootKeyPassword asks for the boot key decryption password immediately
// after the banner and before any other installation prompt. Input is masked
// with '*' as it is typed. Skipped in --quiet mode or when stdin is not an
// interactive terminal (leaving bootKeyPassword empty starts the oracle
// service degraded rather than blocking installation).
func promptBootKeyPassword() {
	if flagQuiet {
		return
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		warn("Non-interactive session — skipping boot key password prompt (oracle service will start degraded)")
		return
	}

	fmt.Println()
	fmt.Println(colored(colorCyan, "  Enter your boot key password:"))
	fmt.Print("  (decrypts root.key/boot.key to enable the oracle service — leave blank to skip): ")

	pw, err := readMaskedLine(fd)
	fmt.Println()
	if err != nil {
		warn("Could not read boot key password: %v — oracle service will start degraded", err)
		return
	}
	bootKeyPassword = pw
	if bootKeyPassword == "" {
		info("No boot key password entered — oracle service will start degraded")
	}
}

// readMaskedLine reads a single line from fd with the terminal in raw mode,
// echoing '*' for every character typed and honouring backspace, until Enter
// or EOF. The terminal is always restored to its prior state before return.
func readMaskedLine(fd int) (string, error) {
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	defer term.Restore(fd, oldState)

	var buf []byte
	one := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(one)
		if err != nil {
			return "", err
		}
		if n == 0 {
			continue
		}
		switch b := one[0]; b {
		case '\r', '\n':
			return string(buf), nil
		case 3: // Ctrl+C
			return "", fmt.Errorf("interrupted")
		case 127, 8: // Backspace / Delete
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
				fmt.Print("\b \b")
			}
		default:
			if b >= 32 && b != 127 {
				buf = append(buf, b)
				fmt.Print("*")
			}
		}
	}
}
