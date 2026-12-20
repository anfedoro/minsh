package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/hiddeco/sshsig"
	"golang.org/x/crypto/ssh"
	"minsh/client/internal/paths"
)

type files map[string][]byte

func (f files) RoundTrip(req *http.Request) (*http.Response, error) {
	data, ok := f[req.URL.String()]
	if !ok {
		return nil, os.ErrNotExist
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
}

func fixture(t *testing.T, v string, data []byte) (source, files) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	base := releases + v + "/"
	sums := []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(data), asset()))
	sig, err := sshsig.Sign(bytes.NewReader(sums), key, sshsig.HashSHA512, "minsh-clients-"+v)
	if err != nil {
		t.Fatal(err)
	}
	f := files{channel: []byte("base=" + releases + v + "\n"), base + "SHA256SUMS": sums, base + "SHA256SUMS.sig": sshsig.Armor(sig), base + asset(): data}
	return source{&http.Client{Transport: f}, key.PublicKey()}, f
}

func TestChannelContract(t *testing.T) {
	for file, want := range map[string]string{"install": "base=" + releases, "deploy/release-signers": "minsh " + signer} {
		data, err := os.ReadFile("../../../" + file)
		if err != nil || !strings.Contains(string(data), want) || file == "install" && len(pin.FindAll(data, 2)) != 1 {
			t.Fatal(file, err)
		}
	}
}

func TestCheckAndConfirm(t *testing.T) {
	var u Session
	ctx := t.Context()
	s, f := fixture(t, "0.12.0", nil)
	run := func(current, target, want string) {
		t.Helper()
		code, _, plan := u.run(ctx, paths.Paths{}, s, current, target)
		if code != want || plan != nil {
			t.Fatalf("got %s, expected %s", code, want)
		}
	}
	run("0.1.1", "0.12.0", "changed")
	run("0.12.0", "", "current")
	run("0.13.0", "", "current")
	run("dev", "", "development")
	run("0.2.1", "", "available")
	run("0.2.1", "0.11.0", "changed")
	run("0.2.1", "", "available")
	f[releases+"0.12.0/SHA256SUMS"][0] ^= 1
	run("0.2.1", "0.12.0", "signature")
	f[channel] = []byte("base=" + releases + "0.12.0/extra")
	run("0.2.1", "", "channel")
	delete(f, channel)
	run("0.2.1", "", "network")
	t.Setenv("MINSH_DISABLE_REMOTE_UPDATE", "1")
	if code, _, _ := u.Run(ctx, paths.Paths{}, ""); code != "disabled" {
		t.Fatal(code)
	}
}

func TestPublicChannel(t *testing.T) {
	if os.Getenv("MINSH_TEST_UPDATE_CHANNEL") != "1" {
		t.Skip("requires public GitHub access")
	}
	r, code := official().lookup(t.Context())
	if code != "" {
		t.Fatal(code)
	}
	t.Log("verified published client", r.version, asset())
}
