// Package update installs only published MINSH clients. The tunnel carries
// an expected version, never a download URL, executable path or command.
package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/hiddeco/sshsig"
	"golang.org/x/crypto/ssh"
	"minsh/client/internal/fssecure"
	"minsh/client/internal/paths"
	"minsh/client/internal/version"
)

const (
	channel  = "https://raw.githubusercontent.com/anfedoro/minsh/main/install"
	releases = "https://github.com/anfedoro/minsh/releases/download/client-v"
	signer   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKAomytnbmDMU7kFrjQw2zvJN9cGR6OwPmDKdHprdN7w"
	numeric  = `(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})`
)

var (
	stable   = regexp.MustCompile("^" + numeric + "$")
	pin      = regexp.MustCompile("(?m)^base=" + regexp.QuoteMeta(releases) + "(" + numeric + ")$")
	checksum = regexp.MustCompile("^[0-9a-f]{64}$")
)

func newer(candidate, current string) bool {
	if !stable.MatchString(candidate) || !stable.MatchString(current) {
		return false
	}
	a, b := strings.Split(candidate, "."), strings.Split(current, ".")
	for i := range a {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func asset() string {
	name := "minsh-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

type source struct {
	http *http.Client
	key  ssh.PublicKey
}

func official() source {
	key, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(signer))
	return source{&http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || r.URL.Scheme != "https" || r.URL.User != nil || r.URL.Host != "release-assets.githubusercontent.com" {
			return http.ErrUseLastResponse
		}
		return nil
	}}, key}
}

func (s source) fetch(ctx context.Context, url string, limit int64, w io.Writer) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	res, err := s.http.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > limit {
		return false
	}
	n, err := io.Copy(w, io.LimitReader(res.Body, limit+1))
	return err == nil && n > 0 && n <= limit
}

type release struct{ version, digest string }

func (s source) lookup(ctx context.Context) (release, string) {
	// Read just the pinned version marker as data. Never execute the installer.
	var installer, manifest, signature bytes.Buffer
	if !s.fetch(ctx, channel, 128<<10, &installer) {
		return release{}, "network"
	}
	pins := pin.FindAllSubmatch(installer.Bytes(), 2)
	if len(pins) != 1 {
		return release{}, "channel"
	}
	v := string(pins[0][1])
	base := releases + v + "/SHA256SUMS"
	if !s.fetch(ctx, base, 64<<10, &manifest) || !s.fetch(ctx, base+".sig", 16<<10, &signature) {
		return release{}, "network"
	}
	sig, err := sshsig.Unarmor(signature.Bytes())
	if err != nil || s.key == nil || sshsig.Verify(bytes.NewReader(manifest.Bytes()), sig, s.key, sig.HashAlgorithm, "minsh-clients-"+v) != nil {
		return release{}, "signature"
	}
	var digest string
	for _, line := range strings.Split(manifest.String(), "\n") {
		hash, name, ok := strings.Cut(line, "  ")
		if ok && name == asset() {
			if digest != "" || !checksum.MatchString(hash) {
				return release{}, "signature"
			}
			digest = hash
		}
	}
	if digest == "" {
		return release{}, "platform"
	}
	return release{v, digest}, ""
}

// A check is scoped to one authenticated connection. Recheck the channel
// and signature after confirmation, before downloading the executable.
type Session struct{ checked release }

func (u *Session) Run(ctx context.Context, p paths.Paths, target string) (string, string, *Plan) {
	if os.Getenv("MINSH_DISABLE_REMOTE_UPDATE") == "1" {
		return "disabled", "", nil
	}
	return u.run(ctx, p, official(), version.Current(), target)
}

func (u *Session) run(ctx context.Context, p paths.Paths, s source, current, target string) (string, string, *Plan) {
	previous := u.checked
	u.checked = release{}
	if target != "" && (target != previous.version || !newer(target, current)) {
		return "changed", "", nil
	}
	r, err := s.lookup(ctx)
	if err != "" {
		return err, "", nil
	}
	if target == "" {
		if !stable.MatchString(current) {
			return "development", r.version, nil
		}
		if !newer(r.version, current) {
			return "current", r.version, nil
		}
		u.checked = r
		return "available", r.version, nil
	}
	if r != previous {
		return "changed", "", nil
	}
	bin, e := os.Executable()
	if e != nil {
		return "install", "", nil
	}
	plan, code := s.stage(ctx, p, bin, current, r)
	return code, r.version, plan
}

type Plan struct {
	bin, temp, backup string
	original          os.FileInfo
	digest            string
}

func (s source) stage(ctx context.Context, p paths.Paths, bin, current string, r release) (*Plan, string) {
	old, err := os.Lstat(bin)
	if err != nil || !old.Mode().IsRegular() || fssecure.RejectSymlinkPath(bin) != nil {
		return nil, "install"
	}
	if reason := installationError(bin, old); reason != "" {
		return nil, reason
	}
	backup := strings.TrimSuffix(bin, filepath.Ext(bin)) + ".previous-" + current + filepath.Ext(bin)
	if _, err = os.Lstat(backup); !os.IsNotExist(err) {
		return nil, "backup"
	}
	f, err := fssecure.CreatePrivateTemp(filepath.Dir(bin), ".minsh-update-*"+filepath.Ext(bin))
	if err != nil {
		return nil, "install"
	}
	plan := &Plan{bin, f.Name(), backup, old, r.digest}
	keep := false
	defer func() {
		if !keep {
			os.Remove(f.Name())
		}
	}()
	ok := s.fetch(ctx, releases+r.version+"/"+asset(), 128<<20, f)
	if ok {
		ok = f.Sync() == nil
	}
	if f.Close() != nil || !ok {
		return nil, "download"
	}
	if !matches(f.Name(), r.digest) {
		return nil, "checksum"
	}
	if os.Chmod(f.Name(), 0700) != nil {
		return nil, "install"
	}
	validate, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	identity, err := exec.CommandContext(validate, f.Name(), "--version").Output()
	if err != nil || !strings.HasPrefix(string(identity), "minsh "+r.version+" ") {
		return nil, "platform"
	}
	if exec.CommandContext(validate, f.Name(), "--config", p.ConfigPath, "--state-dir", p.StateDir, "config", "validate").Run() != nil {
		return nil, "config"
	}
	if ctx.Err() != nil {
		return nil, "install"
	}
	keep = true
	return plan, "restarting"
}

func matches(path, digest string) bool {
	if fssecure.RejectSymlinkPath(path) != nil {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return err == nil && hex.EncodeToString(h.Sum(nil)) == digest
}

func (p *Plan) Discard() { os.Remove(p.temp) }

// Activate runs only after the tunnel, jobs lock and provider processes close.
func (p *Plan) Activate() error {
	defer p.Discard()
	info, err := os.Lstat(p.bin)
	if err != nil || !os.SameFile(info, p.original) || info.Size() != p.original.Size() || !info.ModTime().Equal(p.original.ModTime()) || !matches(p.temp, p.digest) {
		return fmt.Errorf("client changed while updating")
	}
	return p.replace()
}
