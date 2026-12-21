package winservice

import (
	"errors"
	"strings"
)

type Config struct{ Name, DisplayName, Description, Executable, ConfigPath, StateDir, Account string }

// Virtual accounts use the machine identity on the network. A DC needs a
// separate identity even when no directory tools have been configured yet.
func serviceAccount(c Config, dc bool) (string, error) {
	if c.Account == "" {
		return "", errors.New("Windows service install requires an explicit --account; see the Windows service guide")
	}
	virtual := "NT SERVICE\\" + c.Name
	if strings.EqualFold(c.Account, virtual) {
		if dc {
			return "", errors.New("use a separate management host or a dedicated managed service account on a domain controller")
		}
		return virtual, nil
	}
	domain, user, ok := strings.Cut(c.Account, "\\")
	name, managed := strings.CutSuffix(user, "$")
	if !ok || !managed || domain == "" || domain == "." || name == "" ||
		strings.EqualFold(domain, "NT SERVICE") || strings.EqualFold(domain, "NT AUTHORITY") ||
		strings.ContainsAny(domain+name, "\x00\r\n\t /\\$@") {
		return "", errors.New("expected NT SERVICE\\minsh or a managed service account in DOMAIN\\name$ form")
	}
	return c.Account, nil
}
