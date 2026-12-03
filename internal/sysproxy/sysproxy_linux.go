//go:build linux

package sysproxy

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
}

func newRealLinuxRunner() *realLinuxRunner {
	r := &realLinuxRunner{
		uid: os.Geteuid(),
		gid: os.Getegid(),
	}
	if r.uid == 0 {
		sudoUIDStr := strings.TrimSpace(os.Getenv("SUDO_UID"))
		sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER"))
		var usr *user.User
		if sudoUIDStr != "" {
			if u, err := user.LookupId(sudoUIDStr); err == nil {
				usr = u
			}
		}
		if usr == nil && sudoUser != "" && sudoUser != "root" {
			if u, err := user.Lookup(sudoUser); err == nil {
				usr = u
			}
		}
		if usr != nil {
			if uNum, err := strconv.Atoi(usr.Uid); err == nil && uNum > 0 {
				gNum, _ := strconv.Atoi(usr.Gid)
				r.uid = uNum
				r.gid = gNum
				r.homeDir = usr.HomeDir
				r.username = usr.Username
				r.hasCreds = true
				busSock := filepath.Join("/run/user", usr.Uid, "bus")
				if st, serr := os.Stat(busSock); serr == nil && !st.IsDir() {
					r.dbusAddr = "unix:path=" + busSock
				}
			}
		}
	}
	if r.homeDir == "" {
		r.homeDir, _ = os.UserHomeDir()
	}
	return r
}

func newOSRegistryStore() registryStore {
	return &unsupportedRegistryStoreProxy{}
}

func newOSProxyBackend(backupPath string) osProxyBackend {
	runner := newRealLinuxRunner()
	defBackup, defEnv := defaultLinuxConfigPaths(runner.homeDir)
	if strings.TrimSpace(backupPath) == "" {
		backupPath = defBackup
	}
	return newLinuxBackendWithRunner(backupPath, defEnv, runner)
}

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
			env = setEnvVar(env, "HOME", r.homeDir)
		}
		if r.username != "" {
			env = setEnvVar(env, "USER", r.username)
			env = setEnvVar(env, "LOGNAME", r.username)
		}
		uidStr := strconv.Itoa(r.uid)
		env = setEnvVar(env, "XDG_RUNTIME_DIR", filepath.Join("/run/user", uidStr))
		if r.dbusAddr != "" && os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
			env = setEnvVar(env, "DBUS_SESSION_BUS_ADDRESS", r.dbusAddr)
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
		if err := os.MkdirAll(dir, 0o700); err != nil {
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

func (r *realLinuxRunner) Env(key string) string {
	return os.Getenv(key)
}

func setEnvVar(env []string, k, v string) []string {
	prefix := k + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + v
			return env
		}
	}
	return append(env, prefix+v)
}

type unsupportedRegistryStoreProxy struct{}

func (*unsupportedRegistryStoreProxy) GetDWORD(string) (uint32, bool, error) {
	return 0, false, ErrUnsupported
}
func (*unsupportedRegistryStoreProxy) SetDWORD(string, uint32) error { return ErrUnsupported }
func (*unsupportedRegistryStoreProxy) GetString(string) (string, bool, error) {
	return "", false, ErrUnsupported
}
func (*unsupportedRegistryStoreProxy) SetString(string, string) error { return ErrUnsupported }
func (*unsupportedRegistryStoreProxy) DeleteValue(string) error       { return ErrUnsupported }
func (*unsupportedRegistryStoreProxy) Notify() error                  { return ErrUnsupported }
