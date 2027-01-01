package driver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/vm"
)

// testAuthority is a certificate authority made for one test.
type testAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestAuthority(t *testing.T, name string) *testAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-48 * time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testAuthority{cert, key}
}

func (a *testAuthority) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

// serve starts an HTTPS server at 127.0.0.1 whose certificate a issued for
// the given IP address and expiry. It answers with the protocol it was asked
// in.
func (a *testAuthority) serve(t *testing.T, ip string, notAfter time.Time) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "server"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP(ip)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, r.Proto)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0) // refused handshakes
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// fetchOutcome is the body fetch(url) gets in p, or the error it rejects with.
func fetchOutcome(t *testing.T, p *Paserati, url string) string {
	t.Helper()
	p.GetVM().CurrentRealm().SetGlobal("url", vm.NewString(url))
	v, errs := p.RunCode(`await fetch(url).then(r => r.text(), e => e.name + ": " + e.message)`, RunOptions{})
	if len(errs) > 0 {
		t.Fatalf("fetch(%s): %v", url, errs[0])
	}
	return v.ToString()
}

func setFetchRootCAs(t *testing.T, hook func(*vm.VM) *x509.CertPool) {
	t.Helper()
	previous := builtins.FetchRootCAs
	builtins.FetchRootCAs = hook
	t.Cleanup(func() { builtins.FetchRootCAs = previous })
}

func newFetchTestPaserati() *Paserati {
	p := NewPaserati()
	p.SetSkipTypeCheck(true)
	return p
}

func expectRefused(t *testing.T, what, got string) {
	t.Helper()
	if !strings.HasPrefix(got, "TypeError: ") || !strings.Contains(got, "certificate") {
		t.Errorf("%s: got %q, want a certificate error", what, got)
	}
}

// #822: a host chooses the certificate authorities fetch() trusts, and every
// other check still applies.
func TestFetchRootCAs(t *testing.T) {
	trusted, other := newTestAuthority(t, "trusted"), newTestAuthority(t, "other")
	later := time.Now().Add(24 * time.Hour)
	good := trusted.serve(t, "127.0.0.1", later)
	expired := trusted.serve(t, "127.0.0.1", time.Now().Add(-time.Hour))
	wrongHost := trusted.serve(t, "127.0.0.2", later)
	untrusted := other.serve(t, "127.0.0.1", later)

	p := newFetchTestPaserati()
	if builtins.FetchRootCAs != nil {
		t.Fatal("FetchRootCAs is set by default")
	}
	expectRefused(t, "no hook", fetchOutcome(t, p, good.URL))

	setFetchRootCAs(t, func(*vm.VM) *x509.CertPool { return nil })
	expectRefused(t, "hook without an answer", fetchOutcome(t, p, good.URL))

	setFetchRootCAs(t, func(*vm.VM) *x509.CertPool { return trusted.pool() })
	// HTTP/2 stays available, as it is without the hook.
	if got := fetchOutcome(t, p, good.URL); got != "HTTP/2.0" {
		t.Errorf("trusted server: got %q, want HTTP/2.0", got)
	}
	expectRefused(t, "expired certificate", fetchOutcome(t, p, expired.URL))
	expectRefused(t, "certificate for another host", fetchOutcome(t, p, wrongHost.URL))
	expectRefused(t, "certificate of an unknown authority", fetchOutcome(t, p, untrusted.URL))
	expectRefused(t, "redirect to an untrusted server",
		fetchOutcome(t, p, good.URL+"/go?to="+untrusted.URL))

	setFetchRootCAs(t, func(*vm.VM) *x509.CertPool { return x509.NewCertPool() })
	expectRefused(t, "empty list", fetchOutcome(t, p, good.URL))
}

// The list is read for every request, and a connection made under an earlier
// list does not serve a later request.
func TestFetchRootCAsChangeWhileRunning(t *testing.T) {
	authority := newTestAuthority(t, "trusted")
	server := authority.serve(t, "127.0.0.1", time.Now().Add(24*time.Hour))

	pool := authority.pool()
	setFetchRootCAs(t, func(*vm.VM) *x509.CertPool { return pool })
	p := newFetchTestPaserati()
	p.GetVM().GlobalObject.SetOwn("distrust", vm.NewNativeFunction(0, false, "distrust", func([]vm.Value) (vm.Value, error) {
		pool = x509.NewCertPool()
		return vm.Undefined, nil
	}))
	v, errs := p.RunCode(`
		const attempt = () => fetch("`+server.URL+`").then(async r => "ok " + await r.text(), e => e.name);
		const seen = [await attempt(), await attempt()];
		distrust();
		seen.push(await attempt());
		seen.join()`, RunOptions{})
	if len(errs) > 0 {
		t.Fatal(errs[0])
	}
	if got, want := v.ToString(), "ok HTTP/2.0,ok HTTP/2.0,TypeError"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Each VM has a list of its own, as Node's workers do.
func TestFetchRootCAsPerVM(t *testing.T) {
	authority := newTestAuthority(t, "trusted")
	server := authority.serve(t, "127.0.0.1", time.Now().Add(24*time.Hour))
	trusting, refusing := newFetchTestPaserati(), newFetchTestPaserati()
	setFetchRootCAs(t, func(v *vm.VM) *x509.CertPool {
		if v == trusting.GetVM() {
			return authority.pool()
		}
		return x509.NewCertPool()
	})
	if got := fetchOutcome(t, trusting, server.URL); got != "HTTP/2.0" {
		t.Errorf("trusting VM: got %q", got)
	}
	expectRefused(t, "refusing VM", fetchOutcome(t, refusing, server.URL))
}
