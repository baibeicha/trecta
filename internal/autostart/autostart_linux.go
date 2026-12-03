//go:build linux

package autostart

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type realLinuxRunner struct {
	uid      int
	gid      int
	hasCreds bool
	homeDir  string
	username string
	dbusAddr string
	xdgConf  string
}

func newOSBackend() Backend {
	return newLinuxBackendWithRunner(newRealLinuxRunner())
}

func newRealLinuxRunner() *realLinuxRunner {
	r := &realLinuxRunner{
		uid: os.Geteuid(),
		gid: os.Getegid(),
	}
	if r.uid == 0 {
		var usr *user.User
		if sudoUID := strings.TrimSpace(os.Getenv("SUDO_UID")); sudoUID != "" {
			if u, err := user.LookupId(sudoUID); err == nil {
				usr = u
			}
		}
		if usr == nil {
			if sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER")); sudoUser != "" && sudoUser != "root" {
				if u, err := user.Lookup(sudoUser); err == nil {
					usr = u
				}
			}
		}
		if usr != nil {
			if uidNum, err := strconv.Atoi(usr.Uid); err == nil && uidNum > 0 {
				gidNum, _ := strconv.Atoi(usr.Gid)
				r.uid = uidNum
				r.gid = gidNum
				r.homeDir = usr.HomeDir
				r.username = usr.Username
				r.hasCreds = true
				bus := filepath.Join("/run/user", usr.Uid, "bus")
				if st, serr := os.Stat(bus); serr == nil && !st.IsDir() {
					r.dbusAddr = "unix:path=" + bus
				}
			}
		}
	}
	if r.homeDir == "" {
		r.homeDir, _ = os.UserHomeDir()
	}
	if !r.hasCreds {
		if c := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); c != "" {
			r.xdgConf = c
		}
	}
	if r.xdgConf == "" {
		base := r.homeDir
		if base == "" {
			base = os.TempDir()
		}
		r.xdgConf = filepath.Join(base, ".config")
	}
	return r
}

func (r *realLinuxRunner) ConfigHome() string { return r.xdgConf }

func (r *realLinuxRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (r *realLinuxRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if r.hasCreds {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid: uint32(r.uid),
				Gid: uint32(r.gid),
			},
		}
		env := append([]string(nil), os.Environ()...)
		if r.homeDir != "" {
			env = setEnvPair(env, "HOME", r.homeDir)
		}
		if r.username != "" {
			env = setEnvPair(env, "USER", r.username)
			env = setEnvPair(env, "LOGNAME", r.username)
		}
		uidStr := strconv.Itoa(r.uid)
		env = setEnvPair(env, "XDG_RUNTIME_DIR", filepath.Join("/run/user", uidStr))
		if r.dbusAddr != "" && os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
			env = setEnvPair(env, "DBUS_SESSION_BUS_ADDRESS", r.dbusAddr)
		}
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func (r *realLinuxRunner) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (r *realLinuxRunner) WriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if r.hasCreds {
			_ = os.Chown(dir, r.uid, r.gid)
		}
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		return err
	}
	if r.hasCreds {
		_ = os.Chown(path, r.uid, r.gid)
	}
	return nil
}

func (r *realLinuxRunner) Remove(path string) error {
	return os.Remove(path)
}

func (r *realLinuxRunner) Stat(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

func setEnvPair(env []string, k, v string) []string {
	prefix := k + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + v
			return env
		}
	}
	return append(env, prefix+v)
}
