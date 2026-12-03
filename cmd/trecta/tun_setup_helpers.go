package main

import (
	"fmt"
	"strings"
)

type linuxTUNInstallConfig struct {
	setCap   bool
	rootless bool
	force    bool
}

func buildSelfElevateArgs(realExe, subCmd string, cfg linuxTUNInstallConfig) []string {
	args := []string{realExe, "tun", subCmd}
	if subCmd == "install" || subCmd == "install-linux" || subCmd == "ensure" {
		if cfg.setCap {
			args = append(args, "--setcap")
		}
		if !cfg.rootless {
			args = append(args, "--rootless=false")
		}
		if cfg.force {
			args = append(args, "--force")
		}
	}
	return args
}

func isValidLinuxUsername(name string) bool {
	if len(name) == 0 || len(name) > 64 || name == "root" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isUpper && !isDigit && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func formatPolkitResolvedRule(username string) (string, error) {
	u := strings.TrimSpace(username)
	if !isValidLinuxUsername(u) {
		return "", fmt.Errorf("invalid target Linux username %q for polkit rule", username)
	}
	return fmt.Sprintf(`// Managed by trecta tun install (rootless systemd-resolved DNS routing).
polkit.addRule(function(action, subject) {
    if (subject.user == %q &&
        (action.id == "org.freedesktop.resolve1.set-dns-servers" ||
         action.id == "org.freedesktop.resolve1.set-domains" ||
         action.id == "org.freedesktop.resolve1.set-default-route" ||
         action.id == "org.freedesktop.resolve1.revert")) {
        return polkit.Result.YES;
    }
});
`, u), nil
}
