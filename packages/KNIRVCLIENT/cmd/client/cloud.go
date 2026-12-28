// cloud.go — SSH-based remote deployment for "cloud" install mode. Connects
// to an operator-supplied host with a username/password, ensures Docker is
// present, and starts the KNIRVSERVER container there — the remote-host
// analogue of the local install flow in main.go.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// remoteConfigDirName is where staged node keys land on the remote host,
// relative to the SSH user's home directory, before being bind-mounted
// (read-only) into the container at containerKeyStageMount (see main.go) —
// the same canonical container-side location the local install flow uses.
// It does not need to be root-owned itself, since it's only ever accessed
// through that bind mount, which the container process reads as root.
const remoteConfigDirName = ".config/knirv-server/.key"

// promptCloudDeployConfig collects the SSH endpoint, username, and password
// for cloud mode. Each value is taken from its flag/env var override first;
// only unset values are prompted for interactively.
func promptCloudDeployConfig() {
	if flagSSHHost == "" {
		flagSSHHost = strings.TrimSpace(os.Getenv("KNIRV_SSH_HOST"))
	}
	if flagSSHUser == "" {
		flagSSHUser = strings.TrimSpace(os.Getenv("KNIRV_SSH_USER"))
	}
	if pw := os.Getenv("KNIRV_SSH_PASSWORD"); pw != "" {
		sshPassword = pw
	}

	interactive := !flagQuiet && stdinInteractive()

	if flagSSHHost == "" {
		if !interactive {
			fatal("Cloud mode requires --ssh-host (or KNIRV_SSH_HOST) in non-interactive sessions")
		}
		fmt.Println()
		fmt.Println(colored(colorCyan, "  Cloud deployment target:"))
		fmt.Print("  Enter SSH host (IP or hostname): ")
		flagSSHHost = readLine()
		if flagSSHHost == "" {
			fatal("An SSH host is required for cloud deployment")
		}
	}

	if strings.TrimSpace(flagSSHPort) == "" {
		flagSSHPort = "22"
	}

	if flagSSHUser == "" {
		if !interactive {
			fatal("Cloud mode requires --ssh-user (or KNIRV_SSH_USER) in non-interactive sessions")
		}
		fmt.Print("  Enter SSH username: ")
		flagSSHUser = readLine()
		if flagSSHUser == "" {
			fatal("An SSH username is required for cloud deployment")
		}
	}

	if sshPassword == "" {
		if !interactive {
			fatal("Cloud mode requires KNIRV_SSH_PASSWORD in non-interactive sessions")
		}
		fd := int(os.Stdin.Fd())
		fmt.Print("  Enter SSH password: ")
		pw, err := readMaskedLine(fd)
		fmt.Println()
		if err != nil {
			fatal("Could not read SSH password: %v", err)
		}
		sshPassword = pw
	}
}

func readLine() string {
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	return strings.TrimSpace(line)
}

// runCloudDeploy is the cloud-mode entry point: it replaces the local
// install flow entirely, deploying the selected edition image to a remote
// host over SSH instead of to the machine running the installer.
func runCloudDeploy() {
	promptCloudDeployConfig()
	printBanner()

	step("Connecting to %s@%s:%s", flagSSHUser, flagSSHHost, flagSSHPort)
	client, err := sshDial()
	if err != nil {
		fatal("SSH connection failed: %v", err)
	}
	defer client.Close()
	ok("Connected")

	r := &sshRunner{client: client}

	step("Checking Docker on remote host")
	if err := ensureRemoteDocker(r); err != nil {
		fatal("Remote Docker setup failed: %v", err)
	}

	step("Checking for node identity key")
	rootStaged, bootStaged := stageRemoteBootKeys(r)
	if rootStaged || bootStaged {
		promptBootKeyPassword()
	}

	ref := imageRef()
	step("Pulling image %s on remote host", ref)
	if out, err := r.sudo("docker pull " + shellQuote(ref)); err != nil {
		fatal("Remote image pull failed: %v\n%s", err, out)
	}
	ok("Image is up to date")

	step("Removing existing remote container (if any)")
	_, _ = r.sudo("docker rm -f " + shellQuote(containerName))

	step("Starting KNIRVSERVER container on remote host")
	runCmd := shellJoin(remoteDockerRunArgs(ref, rootStaged, bootStaged))
	if !flagQuiet {
		info("%s", runCmd)
	}
	if out, err := r.sudo(runCmd); err != nil {
		fatal("Could not start remote container: %v\n%s\n  Run with --privileged if eBPF capability errors appear in logs.", err, out)
	}
	ok("Container started")

	step("Waiting for health check (up to %s)", healthTimeout)
	healthURL := fmt.Sprintf("http://%s:%s%s", flagSSHHost, flagPort, healthPath)
	if err := waitForHealth(healthURL, healthTimeout); err != nil {
		warn("Health check did not succeed within %s — the container may still be initialising.", healthTimeout)
		warn("Check logs with: ssh %s@%s docker logs %s", flagSSHUser, flagSSHHost, containerName)
	} else {
		ok("KNIRVSERVER is healthy")
	}

	if !flagQuiet {
		fmt.Printf("\n%s Streaming container logs until readiness:\n", colored(colorBlue, "→"))
		fmt.Println(colored(colorGray, "%s", strings.Repeat("─", 60)))
		if err := streamRemoteLogsUntilReady(r, readyLogLine); err != nil {
			warn("Log stream ended before readiness marker was observed: %v", err)
		}
	}

	printSuccessBox(flagSSHHost)
}

// sshDial opens a password-authenticated SSH connection to the configured
// cloud target.
func sshDial() (*ssh.Client, error) {
	config := &ssh.ClientConfig{
		User:            flagSSHUser,
		Auth:            []ssh.AuthMethod{ssh.Password(sshPassword)},
		HostKeyCallback: sshHostKeyCallback(),
		Timeout:         15 * time.Second,
	}
	addr := net.JoinHostPort(flagSSHHost, flagSSHPort)
	return ssh.Dial("tcp", addr, config)
}

// sshHostKeyCallback verifies the remote host key against ~/.ssh/known_hosts,
// prompting the operator to confirm and trust it on first connection (TOFU)
// and refusing outright on a mismatch, which indicates the host key changed
// (a stale entry, or a possible MITM).
func sshHostKeyCallback() ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		khPath := knownHostsPath()
		if khPath != "" {
			if cb, err := knownhosts.New(khPath); err == nil {
				kerr := cb(hostname, remote, key)
				if kerr == nil {
					return nil
				}
				var keyErr *knownhosts.KeyError
				if !isKnownHostsKeyError(kerr, &keyErr) {
					// Some other I/O error reading known_hosts — fall through
					// to the interactive TOFU prompt rather than failing hard.
				} else if len(keyErr.Want) > 0 {
					return fmt.Errorf("REMOTE HOST IDENTIFICATION HAS CHANGED for %s — refusing to connect (possible man-in-the-middle, or the host was reimaged): %w", hostname, kerr)
				}
			}
		}

		fp := ssh.FingerprintSHA256(key)
		fmt.Println()
		warn("The authenticity of host '%s' can't be established.", hostname)
		fmt.Printf("  %s key fingerprint is %s\n", key.Type(), fp)
		fmt.Print("  Are you sure you want to continue connecting (yes/no)? ")
		if strings.ToLower(readLine()) != "yes" {
			return fmt.Errorf("host key verification refused by operator")
		}
		if khPath != "" {
			if err := appendKnownHost(khPath, hostname, key); err != nil {
				warn("Could not record host key in %s: %v", khPath, err)
			}
		}
		return nil
	}
}

func isKnownHostsKeyError(err error, target **knownhosts.KeyError) bool {
	ke, ok := err.(*knownhosts.KeyError)
	if ok {
		*target = ke
	}
	return ok
}

func knownHostsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return home + "/.ssh/known_hosts"
}

func appendKnownHost(path, hostname string, key ssh.PublicKey) error {
	if err := os.MkdirAll(path[:strings.LastIndex(path, "/")], 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key)
	_, err = f.WriteString(line + "\n")
	return err
}

// sshRunner executes commands on the connected remote host, optionally
// escalating via sudo when the SSH user is not already root.
type sshRunner struct {
	client *ssh.Client
}

// output runs cmd and returns its combined stdout+stderr.
func (r *sshRunner) output(cmd string) (string, error) {
	sess, err := r.client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var buf bytes.Buffer
	sess.Stdout = &buf
	sess.Stderr = &buf
	err = sess.Run(cmd)
	return buf.String(), err
}

// sudo runs cmd with root privileges, feeding the SSH password to sudo's
// prompt on stdin when the connected user isn't already root.
func (r *sshRunner) sudo(cmd string) (string, error) {
	if flagSSHUser == "root" {
		return r.output(cmd)
	}
	sess, err := r.client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var buf bytes.Buffer
	sess.Stdout = &buf
	sess.Stderr = &buf
	stdin, err := sess.StdinPipe()
	if err != nil {
		return "", err
	}
	if err := sess.Start("sudo -S -p '' " + cmd); err != nil {
		return "", err
	}
	fmt.Fprintln(stdin, sshPassword)
	_ = stdin.Close()
	err = sess.Wait()
	return buf.String(), err
}

// sudoStream runs cmd with root privileges, streaming combined output to w
// as it's produced (used for `docker logs --follow`).
func (r *sshRunner) sudoStream(cmd string, w io.Writer) error {
	sess, err := r.client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	sess.Stdout = w
	sess.Stderr = w

	if flagSSHUser == "root" {
		return sess.Run(cmd)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		return err
	}
	if err := sess.Start("sudo -S -p '' " + cmd); err != nil {
		return err
	}
	fmt.Fprintln(stdin, sshPassword)
	_ = stdin.Close()
	return sess.Wait()
}

// ensureRemoteDocker checks whether Docker is installed on the remote host
// and, if not, installs it via Docker's official convenience script and
// starts the service.
func ensureRemoteDocker(r *sshRunner) error {
	if out, err := r.output("docker --version"); err == nil {
		info("Remote Docker found: %s", strings.TrimSpace(out))
		return nil
	}

	warn("Docker not found on remote host — installing (this can take a minute)...")
	if out, err := r.sudo("sh -c 'curl -fsSL https://get.docker.com | sh'"); err != nil {
		return fmt.Errorf("docker install script failed: %w\n%s", err, out)
	}
	if out, err := r.sudo("systemctl enable --now docker"); err != nil {
		warn("Could not enable the docker service via systemctl (it may already be running): %v\n%s", err, out)
	}

	out, err := r.output("docker --version")
	if err != nil {
		return fmt.Errorf("docker still not available after install: %w", err)
	}
	ok("Docker installed: %s", strings.TrimSpace(out))
	return nil
}

// stageRemoteBootKeys looks for root.key/boot.key on the local host (the
// machine running the installer — beside its own binary or in its
// invocation cwd, see findHostKey) and uploads whichever are found to the
// remote host's hidden key directory. Each local source is removed after a
// successful upload, mirroring ensureNodeKey's local cleanup, so it doesn't
// linger next to the installer binary once it's safely on the remote host.
func stageRemoteBootKeys(r *sshRunner) (rootStaged, bootStaged bool) {
	rootSrc, rootFound := findHostKey("root.key", "KNIRV_ROOT_KEY_PATH", "ORACLE_ROOT_KEY_PATH")
	bootSrc, bootFound := findHostKey("boot.key", "KNIRV_BOOT_KEY_PATH")

	if !rootFound && !bootFound {
		info("No root.key or boot.key found locally — remote server will run without oracle/bootnode credentials")
		return false, false
	}

	remoteDir := remoteConfigDir()
	if _, err := r.output("mkdir -p " + shellQuote(remoteDir)); err != nil {
		warn("Could not create remote config directory: %v", err)
		return false, false
	}

	if rootFound {
		if err := uploadFile(r, rootSrc, remoteDir+"/root.key"); err != nil {
			warn("Could not stage root.key to remote host: %v", err)
		} else {
			rootStaged = true
			if removeErr := os.Remove(rootSrc); removeErr != nil {
				warn("Staged root.key to remote host but could not remove the local original at %s: %v", rootSrc, removeErr)
			} else {
				info("Staged root.key from %s to remote host and removed the local original", rootSrc)
			}
		}
	}
	if bootFound {
		if err := uploadFile(r, bootSrc, remoteDir+"/boot.key"); err != nil {
			warn("Could not stage boot.key to remote host: %v", err)
		} else {
			bootStaged = true
			if removeErr := os.Remove(bootSrc); removeErr != nil {
				warn("Staged boot.key to remote host but could not remove the local original at %s: %v", bootSrc, removeErr)
			} else {
				info("Staged boot.key from %s to remote host and removed the local original", bootSrc)
			}
		}
	}
	return rootStaged, bootStaged
}

// remoteConfigDir returns the absolute remote path staged keys are uploaded
// to, rooted under the connected SSH user's home directory.
func remoteConfigDir() string {
	// $HOME is resolved on the remote shell rather than assumed locally,
	// since the SSH user's home directory layout is unknown to us here.
	return "$HOME/" + remoteConfigDirName
}

// uploadFile writes the contents of localPath to remotePath on the remote
// host, base64-encoded over the SSH session's stdin (no SFTP subsystem
// dependency required).
func uploadFile(r *sshRunner, localPath, remotePath string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	sess, err := r.client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	stdin, err := sess.StdinPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	sess.Stderr = &stderr

	cmd := fmt.Sprintf("sh -c 'base64 -d > %s && chmod 600 %s'", remotePath, remotePath)
	if err := sess.Start(cmd); err != nil {
		return err
	}
	encoder := base64.NewEncoder(base64.StdEncoding, stdin)
	if _, err := encoder.Write(data); err != nil {
		_ = stdin.Close()
		return err
	}
	_ = encoder.Close()
	_ = stdin.Close()

	if err := sess.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return nil
}

// remoteDockerRunArgs assembles the docker run invocation for the remote
// host. It mirrors dockerRunArgs in main.go but always uses a named volume
// for persistent data (there is no local host directory to bind-mount on a
// remote machine) plus a bind mount for any staged node keys.
func remoteDockerRunArgs(ref string, rootStaged, bootStaged bool) []string {
	args := []string{
		"run", "--detach",
		"--name", containerName,
		"--restart", "unless-stopped",
		"--publish", portPublic + ":" + portPublic,
		"--publish", flagPort + ":" + portGateway,
		"--publish", portBackend + ":" + portBackend,
		"--publish", portAdmin + ":" + portAdmin,
		"--publish", portP2P + ":" + portP2P,
		"--publish", portP2P + ":" + portP2P + "/udp",
		"--publish", portMetrics + ":" + portMetrics,
	}

	if flagPrivileged {
		args = append(args, "--privileged")
	} else {
		args = append(args,
			"--cap-add", "NET_ADMIN",
			"--cap-add", "BPF",
			"--cap-add", "SYS_PTRACE",
			"--cap-add", "PERFMON",
			"--cap-add", "NET_RAW",
			"--security-opt", "seccomp=unconfined",
		)
	}

	args = append(args, "--volume", dataVolumeName+":/var/lib/knirvserver")
	if rootStaged || bootStaged {
		args = append(args, "--volume", remoteConfigDir()+":"+containerKeyStageMount+":ro")
	}

	if bootKeyPassword != "" {
		if rootStaged {
			args = append(args, "-e", "ORACLE_KEY_PASSWORD="+bootKeyPassword)
		}
		if bootStaged {
			args = append(args, "-e", "BOOT_KEY_PASSWORD="+bootKeyPassword)
		}
	}

	args = append(args, ref, serverCommand)
	if flagEnv == "production" {
		args = append(args, "-prod")
	}
	return args
}

// streamRemoteLogsUntilReady tails the remote container's logs over SSH
// until the readiness marker is seen, mirroring streamContainerLogsUntilReady
// but reading from a remote `docker logs --follow` instead of a local one.
func streamRemoteLogsUntilReady(r *sshRunner, marker string) error {
	sess, err := r.client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	pr, pw := io.Pipe()
	sess.Stdout = pw
	sess.Stderr = pw

	cmd := "docker logs --follow --timestamps " + shellQuote(containerName)
	if flagSSHUser != "root" {
		stdin, err := sess.StdinPipe()
		if err != nil {
			return err
		}
		if err := sess.Start("sudo -S -p '' " + cmd); err != nil {
			return err
		}
		fmt.Fprintln(stdin, sshPassword)
		_ = stdin.Close()
	} else if err := sess.Start(cmd); err != nil {
		return err
	}

	done := make(chan struct{})
	go func() {
		_ = sess.Wait()
		_ = pw.Close()
		close(done)
	}()
	defer func() {
		_ = sess.Signal(ssh.SIGKILL)
		select {
		case <-done:
		default:
		}
	}()

	scanner := bufio.NewScanner(pr)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	readySeen := false
	for scanner.Scan() {
		line := scanner.Text()
		fmt.Println(line)
		if shouldStopInstallLogStream(line, marker) {
			readySeen = true
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !readySeen {
		return fmt.Errorf("readiness marker %q not observed", marker)
	}
	return nil
}

// shellQuote wraps s in single quotes for safe inclusion in a remote shell
// command, escaping any embedded single quotes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellJoin renders a docker CLI argument list as a single quoted shell
// command suitable for remote execution over SSH.
func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return "docker " + strings.Join(quoted, " ")
}
