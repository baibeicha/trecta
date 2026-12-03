//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/baibeicha/trectacore/tun"
)

const (
	linuxSudoLinkPath    = "/usr/local/bin/trecta"
	linuxPolkitRulePath  = "/etc/polkit-1/rules.d/49-trecta-resolved.rules"
	selfElevatedEnvGuard = "TRECTA_SELF_ELEVATED"
	targetUserEnvKey     = "TRECTA_TARGET_USER"
)

func printLinuxTUNCheck(d tun.Diagnostic) {
	statusYN := func(ok bool) string {
		if ok {
			return "OK"
		}
		return "MISSING"
	}

	fmt.Printf("trecta TUN diagnostics (linux/%s):\n", runtime.GOARCH)
	fmt.Printf("  binary:         %s\n", d.ExePath)
	if d.RealExePath != "" && d.RealExePath != d.ExePath {
		fmt.Printf("  resolved:       %s\n", d.RealExePath)
	}
	sudoState := "MISSING (go install path not in sudo secure_path)"
	if d.InSudoPath {
		sudoState = "OK -> " + d.SymlinkTarget
	}
	fmt.Printf("  sudo PATH:      %s\n", sudoState)
	if d.TunDeviceErr != "" {
		fmt.Printf("  /dev/net/tun:   FAIL (%s)\n", d.TunDeviceErr)
	} else {
		fmt.Printf("  /dev/net/tun:   %s\n", statusYN(d.TunDeviceOK))
	}
	priv := "MISSING (need root)"
	if d.IsRoot {
		priv = "OK (root)"
	} else if d.HasCapNetAdm {
		priv = "OK (CAP_NET_ADMIN)"
	}
	fmt.Printf("  privileges:     %s\n", priv)
	dnsState := statusYN(d.DNSWritable)
	if d.DNSErr != "" && !d.DNSWritable {
		dnsState = "NEED ROOT (" + d.DNSErr + ")"
	}
	fmt.Printf("  DNS (%s): %s\n", d.DNSMode, dnsState)

	if d.Ready {
		fmt.Println("\nTUN backend is ready on Linux.")
		return
	}
	fmt.Println("\nRecommended action:")
	fmt.Println("  trecta tun install   (self-elevates via sudo once; enables `sudo trecta` + rootless TUN)")
	for _, h := range d.Hints {
		fmt.Printf("  - %s\n", h)
	}
}

func resolveCurrentAndRealExe() (exe, realExe string, err error) {
	exe, err = os.Executable()
	if err != nil {
		return "", "", fmt.Errorf("resolve executable: %w", err)
	}
	realExe, rerr := filepath.EvalSymlinks(exe)
	if rerr != nil {
		realExe = exe
	}
	return exe, realExe, nil
}

func selfElevateTUNSubcommand(realExe, subCmd string, cfg linuxTUNInstallConfig) error {
	if os.Getenv(selfElevatedEnvGuard) == "1" {
		return fmt.Errorf("root privileges required (elevation attempt still lacked euid=0)")
	}
	elevArgs := buildSelfElevateArgs(realExe, subCmd, cfg)

	curUser := strings.TrimSpace(os.Getenv("USER"))
	if curUser == "" || curUser == "root" {
		if u, err := user.Current(); err == nil {
			curUser = u.Username
		}
	}

	if sudoPath, err := exec.LookPath("sudo"); err == nil {
		fmt.Printf("Elevating via sudo to configure Linux TUN for %s...\n", realExe)
		cmdArgs := append([]string{"env", selfElevatedEnvGuard + "=1", targetUserEnvKey + "=" + curUser}, elevArgs...)
		cmd := exec.Command(sudoPath, cmdArgs...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}

	if pkexecPath, err := exec.LookPath("pkexec"); err == nil {
		fmt.Printf("Elevating via pkexec to configure Linux TUN for %s...\n", realExe)
		cmdArgs := append([]string{"env", selfElevatedEnvGuard + "=1", targetUserEnvKey + "=" + curUser}, elevArgs...)
		cmd := exec.Command(pkexecPath, cmdArgs...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}

	return fmt.Errorf("neither `sudo` nor `pkexec` found; re-run as root:\n  %s tun %s", realExe, subCmd)
}

func resolveInstallTargetUser() string {
	for _, envKey := range []string{targetUserEnvKey, "SUDO_USER"} {
		v := strings.TrimSpace(os.Getenv(envKey))
		if isValidLinuxUsername(v) {
			return v
		}
	}
	return ""
}

func installLinuxTUN(cfg linuxTUNInstallConfig) error {
	_, realExe, err := resolveCurrentAndRealExe()
	if err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return selfElevateTUNSubcommand(realExe, "install", cfg)
	}

	if err := os.MkdirAll(filepath.Dir(linuxSudoLinkPath), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(linuxSudoLinkPath), err)
	}
	if realExe != linuxSudoLinkPath {
		if info, lerr := os.Lstat(linuxSudoLinkPath); lerr == nil {
			if info.Mode()&os.ModeSymlink == 0 && !cfg.force {
				return fmt.Errorf("%s already exists as a regular file (pass --force to replace)", linuxSudoLinkPath)
			}
		}
		tmpLink := linuxSudoLinkPath + ".tmp"
		_ = os.Remove(tmpLink)
		if err := os.Symlink(realExe, tmpLink); err != nil {
			return fmt.Errorf("create symlink %s -> %s: %w", linuxSudoLinkPath, realExe, err)
		}
		if err := os.Rename(tmpLink, linuxSudoLinkPath); err != nil {
			_ = os.Remove(tmpLink)
			return fmt.Errorf("install symlink %s: %w", linuxSudoLinkPath, err)
		}
		fmt.Printf("Symlink installed: %s -> %s (`sudo trecta ...` now works)\n", linuxSudoLinkPath, realExe)
	}

	if _, err := os.Stat("/dev/net/tun"); err != nil {
		if modprobe, merr := exec.LookPath("modprobe"); merr == nil {
			if out, rerr := exec.Command(modprobe, "tun").CombinedOutput(); rerr != nil {
				fmt.Fprintf(os.Stderr, "warning: modprobe tun failed: %v (%s)\n", rerr, strings.TrimSpace(string(out)))
			}
		}
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return fmt.Errorf("/dev/net/tun still unavailable: %w", err)
	}
	fmt.Println("/dev/net/tun is available")

	rootlessCapOK := false
	polkitOK := false
	wantRootless := cfg.rootless || cfg.setCap
	if wantRootless {
		if setcapPath, lookErr := exec.LookPath("setcap"); lookErr == nil {
			if out, cerr := exec.Command(setcapPath, "cap_net_admin,cap_net_raw+eip", realExe).CombinedOutput(); cerr != nil {
				fmt.Fprintf(os.Stderr, "warning: setcap failed: %v (%s)\n", cerr, strings.TrimSpace(string(out)))
			} else {
				rootlessCapOK = true
				fmt.Printf("Capabilities granted on %s (cap_net_admin,cap_net_raw+eip)\n", realExe)
			}
		} else if cfg.setCap {
			return fmt.Errorf("setcap not found (install libcap2-bin / libcap): %w", lookErr)
		} else {
			fmt.Println("note: `setcap` binary not installed; skipping rootless capabilities (sudo trecta still works)")
		}

		if polkitDir := filepath.Dir(linuxPolkitRulePath); dirExists(polkitDir) {
			if targetUser := resolveInstallTargetUser(); targetUser != "" {
				if ruleText, rerr := formatPolkitResolvedRule(targetUser); rerr == nil {
					if werr := os.WriteFile(linuxPolkitRulePath, []byte(ruleText), 0o644); werr != nil {
						fmt.Fprintf(os.Stderr, "warning: failed writing %s: %v\n", linuxPolkitRulePath, werr)
					} else {
						polkitOK = true
						fmt.Printf("Polkit DNS rule installed: %s (user=%s)\n", linuxPolkitRulePath, targetUser)
					}
				}
			}
		}
	}

	fmt.Println("\nUsage:")
	if rootlessCapOK && polkitOK {
		fmt.Println("  Rootless ready (no sudo needed on systemd-resolved distros):")
		fmt.Println("    trecta start --tun")
		fmt.Println("    trecta serve --tun  +  trecta tui")
	}
	fmt.Println("  With sudo (now works everywhere without full path):")
	fmt.Println("    sudo trecta serve --tun  +  trecta tui")
	fmt.Println("    sudo trecta start --tun")
	return nil
}

func uninstallLinuxTUN() error {
	_, realExe, err := resolveCurrentAndRealExe()
	if err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return selfElevateTUNSubcommand(realExe, "uninstall", linuxTUNInstallConfig{})
	}

	if info, err := os.Lstat(linuxSudoLinkPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(linuxSudoLinkPath); err != nil {
			return fmt.Errorf("remove %s: %w", linuxSudoLinkPath, err)
		}
		fmt.Printf("Removed symlink: %s\n", linuxSudoLinkPath)
	}
	if _, err := os.Stat(linuxPolkitRulePath); err == nil {
		if err := os.Remove(linuxPolkitRulePath); err != nil {
			return fmt.Errorf("remove %s: %w", linuxPolkitRulePath, err)
		}
		fmt.Printf("Removed polkit rule: %s\n", linuxPolkitRulePath)
	}
	if setcapPath, err := exec.LookPath("setcap"); err == nil && realExe != "" {
		_ = exec.Command(setcapPath, "-r", realExe).Run()
		fmt.Printf("Cleared capabilities on: %s\n", realExe)
	}
	return nil
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
