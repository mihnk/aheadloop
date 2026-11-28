package kube

import (
	"archive/tar"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// stageServer serves inputs to the stage container and receives outputs
// from the collect container of this worker's Pods. It listens on the
// worker Pod's network only (a NetworkPolicy admits execution Pods), speaks
// TLS with a key generated at start (each Pod pins the certificate through
// its Secret), and authenticates each call with the Job's token. A token
// grants exactly: one input download, the collection decision, and one
// output upload of the declared paths, for that Job. It can never submit a
// result: results go from this worker to the server over mTLS, with the
// exit status read from the Kubernetes API.
type stageServer struct {
	b     *Backend
	ln    net.Listener
	srv   *http.Server
	url   string
	caPEM []byte

	mu      sync.Mutex
	byToken map[string]*jobState
}

func newStageServer(b *Backend, listen, advertise string) (*stageServer, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, fmt.Errorf("stage_listen: %w", err)
	}
	if advertise == "" {
		ip := os.Getenv("POD_IP")
		if ip == "" {
			return nil, errors.New("kubernetes.stage_url is required when POD_IP is not set (the Helm chart sets it)")
		}
		advertise = "https://" + net.JoinHostPort(ip, port)
	}
	u, err := url.Parse(advertise)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("stage_url %q must be https://host:port", advertise)
	}
	cert, caPEM, err := selfSigned(u.Hostname())
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("stage listener: %w", err)
	}
	s := &stageServer{b: b, ln: ln, url: strings.TrimRight(advertise, "/"), caPEM: caPEM, byToken: map[string]*jobState{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/stage", s.auth(s.stageInputs))
	mux.HandleFunc("GET /v1/collect", s.auth(s.collect))
	mux.HandleFunc("PUT /v1/outputs", s.auth(s.outputs))
	s.srv = &http.Server{Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	return s, nil
}

func (s *stageServer) serve(ctx context.Context) {
	go func() {
		<-ctx.Done()
		s.srv.Close()
	}()
	s.srv.ServeTLS(s.ln, "", "")
}

// selfSigned creates an ECDSA P-256 certificate for host (crypto/x509).
func selfSigned(host string) (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "aheadloop kubernetes stage"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(90 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true, DNSNames: []string{"localhost"}}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = append(tpl.DNSNames, host)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	c, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
	return c, certPEM, err
}

func (s *stageServer) register(j *jobState) {
	s.mu.Lock()
	s.byToken[j.token] = j
	s.mu.Unlock()
}

func (s *stageServer) unregister(j *jobState) {
	s.mu.Lock()
	delete(s.byToken, j.token)
	s.mu.Unlock()
}

func (s *stageServer) auth(h func(http.ResponseWriter, *http.Request, *jobState)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var j *jobState
		if ok && len(tok) == 64 {
			s.mu.Lock()
			for t, x := range s.byToken { // constant-time comparison over the (bounded) set
				if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 {
					j = x
				}
			}
			s.mu.Unlock()
		}
		if j == nil {
			http.Error(rw, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(rw, r, j)
	}
}

// stageInputs streams the Job's inputs once: the workspace (or build
// context) and each consumed artifact, every regular file with its SHA-256
// (verified by the stage container while writing).
func (s *stageServer) stageInputs(rw http.ResponseWriter, r *http.Request, j *jobState) {
	s.b.mu.Lock()
	again := j.staged
	j.staged = true
	s.b.mu.Unlock()
	if again {
		http.Error(rw, "inputs were already staged", http.StatusConflict)
		return
	}
	rw.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(rw)
	if err := writeTree(tw, "workspace", j.stageDir); err != nil {
		s.b.log("%s: staging: %v", j.name, err)
		return // the stage container sees a truncated archive and fails
	}
	// Mount points for artifacts inside the workspace (the runtime cannot
	// create them in a read-only workspace).
	for _, a := range j.artifacts {
		if rel, ok := strings.CutPrefix(a.target, "/workspace/"); ok && filepath.IsLocal(rel) {
			h := &tar.Header{Name: "workspace/" + rel + "/", Typeflag: tar.TypeDir, Mode: 0o775}
			if a.file {
				h = &tar.Header{Name: "workspace/" + rel, Typeflag: tar.TypeReg, Mode: 0o664, PAXRecords: map[string]string{paxDigest: emptySHA256}}
			}
			if err := tw.WriteHeader(h); err != nil {
				return
			}
		}
	}
	for _, a := range j.artifacts {
		if err := writeTree(tw, "artifacts/"+fmt.Sprint(a.index), a.src); err != nil {
			s.b.log("%s: staging artifact: %v", j.name, err)
			return
		}
	}
	tw.Close()
}

// collect answers the collector: wait until the check ended, then whether
// to upload and which declared paths.
func (s *stageServer) collect(rw http.ResponseWriter, r *http.Request, j *jobState) {
	t := time.NewTimer(50 * time.Second)
	defer t.Stop()
	select {
	case d := <-j.decision:
		j.decision <- d // keep it for a retried poll
		json.NewEncoder(rw).Encode(d)
		j.readOnce.Do(func() { close(j.read) })
	case <-t.C:
		json.NewEncoder(rw).Encode(map[string]bool{"wait": true})
	case <-r.Context().Done():
	}
}

// outputs receives the declared outputs of a passed execution, once.
func (s *stageServer) outputs(rw http.ResponseWriter, r *http.Request, j *jobState) {
	var d collectDecision
	select {
	case d = <-j.decision:
		j.decision <- d
	default:
		http.Error(rw, "the check has not ended", http.StatusConflict)
		return
	}
	s.b.mu.Lock()
	done := j.uploadDone
	j.uploadDone = true
	s.b.mu.Unlock()
	if !d.Collect || done {
		http.Error(rw, "no upload is expected", http.StatusConflict)
		return
	}
	allowed := map[string]bool{}
	for _, p := range d.Paths {
		allowed[path.Clean(p)] = true
	}
	err := extractOutputs(io.LimitReader(r.Body, j.outMax+1<<20), j.outDir, allowed, j.outMax, j.outRegularOnly)
	j.uploadErr = err
	close(j.uploaded)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	rw.WriteHeader(http.StatusNoContent)
}

// maxOutputEntries bounds the entries of one execution's outputs.
const maxOutputEntries = 100_000

// extractOutputs writes the uploaded declared paths into dir (os.Root
// confinement; only entries under an allowed path; at most max bytes).
// Existing content at a declared path is replaced. With regularOnly, every
// entry must be a regular file (build outputs): a link or directory is
// refused, so nothing read later can lead outside dir.
func extractOutputs(r io.Reader, dir string, allowed map[string]bool, maxBytes int64, regularOnly bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	under := func(name string) string {
		for p := range allowed {
			if name == p || strings.HasPrefix(name, p+"/") {
				return p
			}
		}
		return ""
	}
	cleared := map[string]bool{}
	var total int64
	entries := 0
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("output archive: %w", err)
		}
		if entries++; entries > maxOutputEntries {
			return fmt.Errorf("outputs have more than %d entries", maxOutputEntries)
		}
		name := path.Clean(h.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("output entry %q escapes the workspace", h.Name)
		}
		p := under(name)
		if p == "" {
			return fmt.Errorf("output entry %q is not a declared output", h.Name)
		}
		if regularOnly && (h.Typeflag != tar.TypeReg || name != p) {
			return fmt.Errorf("output entry %q must be the declared regular file (links and directories are refused)", h.Name)
		}
		if !cleared[p] {
			root.RemoveAll(p)
			cleared[p] = true
		}
		if d := path.Dir(name); d != "." {
			if err := root.MkdirAll(d, 0o700); err != nil {
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o700); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := root.Symlink(h.Linkname, name); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > maxBytes {
				return fmt.Errorf("outputs exceed %d MiB", maxBytes>>20)
			}
			f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(h.Mode)&0o755|0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, io.LimitReader(tr, h.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("output entry %q has an unsupported type", h.Name)
		}
	}
	return nil
}
