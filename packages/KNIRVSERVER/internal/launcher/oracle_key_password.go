package launcher

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"syscall"
)

// ORACLE_KEY_PASSWORD decrypts the node's root.key. The launcher and the children it starts
// read it from the environment. An environment value given on the command line
// (`sudo ORACLE_KEY_PASSWORD=... ./dist/knirv-server`) is visible to other local users through
// process listings and lands in shell history. ORACLE_KEY_PASSWORD_FILE names a file that holds
// the password instead, so only the file path appears on the command line.
const (
	oracleKeyPasswordEnv     = "ORACLE_KEY_PASSWORD"
	oracleKeyPasswordFileEnv = "ORACLE_KEY_PASSWORD_FILE"
	oracleKeyPasswordFileMax = 4096
	// oracleKeyPasswordDefaultFile is the documented root-owned password file.
	// It lets sudo launches avoid placing either a password or a file path in
	// the command line. An explicitly configured file still takes precedence.
	oracleKeyPasswordDefaultFile = "/etc/knirv/oracle.pass"
)

// oracleKeyPasswordEUID returns the effective uid that must own the password file. It is a
// variable so tests can exercise the ownership refusal without root.
var oracleKeyPasswordEUID = os.Geteuid

// oracleKeyPasswordDefaultPath is a variable only so tests can exercise the
// no-environment launch path without touching /etc.
var oracleKeyPasswordDefaultPath = func() string { return oracleKeyPasswordDefaultFile }

// resolveOracleKeyPasswordFile is called once at startup, after the shared environment (.env)
// is loaded, so the file form works from the process environment or from .env.
//
// When ORACLE_KEY_PASSWORD_FILE is set, the file wins: its value replaces any
// ORACLE_KEY_PASSWORD already in the environment, and a warning says so. The value is placed
// back in this process's environment, which is where the backend, the oracle and the gateway
// already read it, so they see the same thing as the environment form. Nothing is placed in
// argv. When only ORACLE_KEY_PASSWORD is set, one warning says the environment form is visible
// to other local users. Neither the value nor the file contents are ever logged.
func resolveOracleKeyPasswordFile() error {
	path, configured := os.LookupEnv(oracleKeyPasswordFileEnv)
	envSet := os.Getenv(oracleKeyPasswordEnv) != ""
	usingDefault := false

	if path == "" {
		if envSet {
			log.Printf("[KEY] WARNING: ORACLE_KEY_PASSWORD came from the environment; it is visible to other local users through process listings and shell history. Prefer ORACLE_KEY_PASSWORD_FILE.")
			return nil
		}
		path = oracleKeyPasswordDefaultPath()
		usingDefault = !configured && path != ""
	}

	if envSet {
		log.Printf("[KEY] WARNING: ORACLE_KEY_PASSWORD and ORACLE_KEY_PASSWORD_FILE are both set; using the file and ignoring the environment value")
	}

	password, err := readOracleKeyPasswordFile(path)
	if err != nil {
		// The conventional file is optional: nodes without a root.key, and
		// first-run testnet nodes, remain usable. Once it exists, however, any
		// unsafe ownership/mode/type or read error is fatal rather than silently
		// starting a root node with locked credentials.
		if usingDefault && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.Setenv(oracleKeyPasswordEnv, password); err != nil {
		return fmt.Errorf("ORACLE_KEY_PASSWORD_FILE: cannot set %s for child services: %w", oracleKeyPasswordEnv, err)
	}
	if usingDefault {
		log.Printf("[KEY] ORACLE_KEY_PASSWORD loaded from canonical password file (value not logged)")
	} else {
		log.Printf("[KEY] ORACLE_KEY_PASSWORD loaded from ORACLE_KEY_PASSWORD_FILE (value not logged)")
	}
	return nil
}

// readOracleKeyPasswordFile returns the password stored in path. The file must be a regular
// file (not a symbolic link, directory, device or FIFO), owned by the effective user, and no
// more open than mode 0600. One trailing newline is removed; nothing else is changed.
//
// The checks run on the open descriptor, not on the path, so the file cannot be replaced
// between the check and the read. O_NOFOLLOW refuses a symbolic link at the final component,
// and O_NONBLOCK keeps a FIFO from blocking the open (the regular-file check then refuses it).
func readOracleKeyPasswordFile(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("%s %s: cannot open (a symbolic link is refused): %w", oracleKeyPasswordFileEnv, path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%s %s: cannot inspect: %w", oracleKeyPasswordFileEnv, path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s %s: not a regular file", oracleKeyPasswordFileEnv, path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("%s %s: owner cannot be determined on this platform", oracleKeyPasswordFileEnv, path)
	}
	if euid := oracleKeyPasswordEUID(); int(st.Uid) != euid {
		return "", fmt.Errorf("%s %s: must be owned by the effective user (uid %d)", oracleKeyPasswordFileEnv, path, euid)
	}
	// info.Mode().Perm() drops the setuid, setgid and sticky bits, so the full mode is read from
	// the descriptor: any bit beyond 0600, including those three, is refused.
	if mode := uint32(st.Mode) & 0o7777; mode&^0o600 != 0 {
		return "", fmt.Errorf("%s %s: mode %04o is too open; use 0600 or stricter", oracleKeyPasswordFileEnv, path, mode)
	}

	raw, err := io.ReadAll(io.LimitReader(f, oracleKeyPasswordFileMax+1))
	if err != nil {
		return "", fmt.Errorf("%s %s: read failed: %w", oracleKeyPasswordFileEnv, path, err)
	}
	defer func() {
		for i := range raw {
			raw[i] = 0
		}
	}()
	if len(raw) > oracleKeyPasswordFileMax {
		return "", fmt.Errorf("%s %s: larger than %d bytes", oracleKeyPasswordFileEnv, path, oracleKeyPasswordFileMax)
	}

	password := strings.TrimSuffix(string(raw), "\n")
	if password == "" {
		return "", fmt.Errorf("%s %s: file holds no password", oracleKeyPasswordFileEnv, path)
	}
	return password, nil
}
