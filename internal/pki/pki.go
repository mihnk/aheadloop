// Package pki provisions and checks the identities of distributed
// Aheadloop: a private certificate authority owned by the central
// server, mutually authenticated TLS, and a server-side registry that is
// the authority for every identity's role, projects and revocation.
//
// It uses the Go standard library's X.509, ECDSA and TLS implementations;
// it implements no cryptographic primitive. Certificates carry the
// identity's name (CN) and role (OU) for diagnostics, but authorization
// always comes from the registry entry of the certificate's serial number:
// a certificate the registry does not know, or knows as revoked, expired
// or with another name or role, is rejected even if the CA signed it.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Roles. A credential has exactly one role.
const (
	RoleAdmin     = "admin"     // policy approval, credentials, administration
	RoleDeveloper = "developer" // developer or agent client of authorized projects
	RoleWorker    = "worker"    // execution infrastructure; never a client
	RoleObserver  = "observer"  // read-only console access
	// RoleCI runs CI verification (aheadloop ci verify) for its projects:
	// CI sessions only; no policy approval, administration or worker access.
	RoleCI = "ci"
)

// Permissions grant an identity more than its role does.
const (
	// PermApprove lets a developer approve policies of its projects (an
	// explicit, administrator-issued exception; never the default).
	PermApprove = "policy:approve"
)

// AllProjects in an identity's project list authorizes every project.
const AllProjects = "*"

// File names inside a PKI directory (server side).
const (
	CACert     = "ca.pem"
	CAKey      = "ca-key.pem"
	ServerCert = "server.pem"
	ServerKey  = "server-key.pem"
	Registry   = "access.json"
)

// File names of an issued credential bundle.
const (
	BundleCA   = "ca.pem"
	BundleCert = "cert.pem"
	BundleKey  = "key.pem"
)

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

// ValidName reports whether s is a valid identity or project name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Identity is one provisioned credential, as the registry records it.
type Identity struct {
	Name        string    `json:"name"`
	Role        string    `json:"role"`
	Projects    []string  `json:"projects,omitempty"`
	Permissions []string  `json:"permissions,omitempty"`
	Serial      string    `json:"serial"`      // certificate serial (hex)
	Fingerprint string    `json:"fingerprint"` // SHA-256 of the certificate (hex)
	IssuedAt    time.Time `json:"issued_at"`
	NotAfter    time.Time `json:"not_after"`
	Revoked     bool      `json:"revoked,omitempty"`
	RevokedAt   time.Time `json:"revoked_at,omitzero"`
}

// Can reports whether the identity may access project p.
func (i Identity) Can(p string) bool {
	return slices.Contains(i.Projects, AllProjects) || slices.Contains(i.Projects, p)
}

// AllProjects reports whether the identity is authorized for every project.
func (i Identity) All() bool { return slices.Contains(i.Projects, AllProjects) }

// Has reports whether the identity holds a permission.
func (i Identity) Has(perm string) bool { return slices.Contains(i.Permissions, perm) }

func validRole(r string) bool {
	return r == RoleAdmin || r == RoleDeveloper || r == RoleWorker || r == RoleObserver || r == RoleCI
}

// ---------- creation ----------

func newKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func writePEM(name, typ string, der []byte, perm os.FileMode) error {
	return writeFileAtomic(name, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), perm)
}

// writeFileAtomic replaces name with b durably: a uniquely named temporary
// file in the same directory, fsynced, renamed into place, and the
// directory fsynced (a crash leaves the old or the new content, never a
// torn or empty file; concurrent writers never share a temporary file).
func writeFileAtomic(name string, b []byte, perm os.FileMode) error {
	dir := filepath.Dir(name)
	f, err := os.CreateTemp(dir, "."+filepath.Base(name)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		return err
	}
	ok = true
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func writeKey(name string, k *ecdsa.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return err
	}
	return writePEM(name, "PRIVATE KEY", der, 0o600)
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// Init creates a PKI directory: a CA, the server's certificate for hosts
// (DNS names or IP addresses) and an empty registry. It refuses to
// overwrite an existing CA.
func Init(dir string, hosts []string, days int) error {
	if days <= 0 {
		days = 397
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if exists(filepath.Join(dir, CAKey)) {
		return fmt.Errorf("%s already contains a certificate authority", dir)
	}
	caKey, err := newKey()
	if err != nil {
		return err
	}
	sn, err := serial()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ca := &x509.Certificate{SerialNumber: sn, Subject: pkix.Name{CommonName: "Aheadloop server CA", Organization: []string{"aheadloop"}},
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(5, 0, 0), IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	if err := writeKey(filepath.Join(dir, CAKey), caKey); err != nil {
		return err
	}
	if err := writePEM(filepath.Join(dir, CACert), "CERTIFICATE", caDER, 0o644); err != nil {
		return err
	}
	if err := IssueServer(dir, hosts, days); err != nil {
		return err
	}
	if !exists(filepath.Join(dir, Registry)) {
		return saveRegistry(filepath.Join(dir, Registry), map[string]Identity{})
	}
	return nil
}

func loadCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, err := os.ReadFile(filepath.Join(dir, CACert))
	if err != nil {
		return nil, nil, err
	}
	kb, err := os.ReadFile(filepath.Join(dir, CAKey))
	if err != nil {
		return nil, nil, fmt.Errorf("the CA key is required to issue credentials: %w", err)
	}
	cp, _ := pem.Decode(cb)
	kp, _ := pem.Decode(kb)
	if cp == nil || kp == nil {
		return nil, nil, errors.New("invalid CA files")
	}
	cert, err := x509.ParseCertificate(cp.Bytes)
	if err != nil {
		return nil, nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(kp.Bytes)
	if err != nil {
		return nil, nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("unsupported CA key type")
	}
	return cert, ek, nil
}

// IssueServer (re)issues the server certificate (rotation).
func IssueServer(dir string, hosts []string, days int) error {
	ca, caKey, err := loadCA(dir)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		hosts = []string{"localhost", "127.0.0.1"}
	}
	key, err := newKey()
	if err != nil {
		return err
	}
	sn, err := serial()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	t := &x509.Certificate{SerialNumber: sn, Subject: pkix.Name{CommonName: "aheadloop-server", Organization: []string{"aheadloop"}},
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(0, 0, days), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			t.IPAddresses = append(t.IPAddresses, ip)
		} else {
			t.DNSNames = append(t.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, ca, &key.PublicKey, caKey)
	if err != nil {
		return err
	}
	if err := writeKey(filepath.Join(dir, ServerKey), key); err != nil {
		return err
	}
	return writePEM(filepath.Join(dir, ServerCert), "CERTIFICATE", der, 0o644)
}

// IssueInput describes a credential to issue.
type IssueInput struct {
	Role        string
	Name        string
	Projects    []string
	Permissions []string
	Days        int    // default 90
	Out         string // bundle directory (must not exist or be empty)
}

// Issue signs a client certificate (TLS client authentication only),
// records it in the registry and writes the bundle (ca.pem, cert.pem and a
// 0600 key.pem) into in.Out. Admin credentials are issued only on request;
// they are never written into agent workspaces by Aheadloop.
func Issue(dir string, in IssueInput) (Identity, error) {
	var id Identity
	if !validRole(in.Role) {
		return id, fmt.Errorf("role must be %s, %s, %s, %s or %s", RoleAdmin, RoleDeveloper, RoleCI, RoleWorker, RoleObserver)
	}
	if !ValidName(in.Name) {
		return id, fmt.Errorf("invalid name %q", in.Name)
	}
	for _, p := range in.Projects {
		if p != AllProjects && !ValidName(p) {
			return id, fmt.Errorf("invalid project %q", p)
		}
	}
	for _, p := range in.Permissions {
		if p != PermApprove {
			return id, fmt.Errorf("unknown permission %q", p)
		}
		if in.Role != RoleDeveloper {
			return id, fmt.Errorf("permission %s applies to developer identities only", p)
		}
	}
	if in.Role == RoleCI && (len(in.Projects) != 1 || in.Projects[0] == AllProjects) {
		// One CI credential per project: the server binds every CI session
		// to the credential's project, whatever the checkout's
		// aheadloop.json names.
		return id, errors.New("a CI identity names exactly one project (no \"*\"; issue one CI credential per project)")
	}
	if in.Role == RoleWorker && len(in.Projects) > 0 {
		return id, errors.New("worker identities are not bound to projects (assignments scope their access)")
	}
	// a developer or observer credential may name no project; its
	// access then comes only from the team memberships the server records
	// (none until an administrator adds it to a team).
	if in.Role == RoleAdmin {
		in.Projects = []string{AllProjects}
	}
	if in.Days <= 0 {
		in.Days = 90
	}
	if in.Out == "" {
		return id, errors.New("an output directory is required")
	}
	if ents, err := os.ReadDir(in.Out); err == nil && len(ents) > 0 {
		return id, fmt.Errorf("%s is not empty", in.Out)
	}
	reg := filepath.Join(dir, Registry)
	if m, err := loadRegistry(reg); err == nil {
		if err := nameConflict(m, in.Name, in.Role); err != nil {
			return id, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return id, err
	}
	ca, caKey, err := loadCA(dir)
	if err != nil {
		return id, err
	}
	key, err := newKey()
	if err != nil {
		return id, err
	}
	sn, err := serial()
	if err != nil {
		return id, err
	}
	now := time.Now().UTC()
	t := &x509.Certificate{SerialNumber: sn, Subject: pkix.Name{CommonName: in.Name, OrganizationalUnit: []string{in.Role}, Organization: []string{"aheadloop"}},
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(0, 0, in.Days), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, t, ca, &key.PublicKey, caKey)
	if err != nil {
		return id, err
	}
	fp := sha256.Sum256(der)
	id = Identity{Name: in.Name, Role: in.Role, Projects: in.Projects, Permissions: in.Permissions, Serial: hex.EncodeToString(sn.Bytes()),
		Fingerprint: hex.EncodeToString(fp[:]), IssuedAt: now, NotAfter: t.NotAfter}
	cab, err := os.ReadFile(filepath.Join(dir, CACert))
	if err != nil {
		return id, err
	}
	// The name check is repeated under the registry lock (another process
	// may have issued the name meanwhile); the bundle is written only for a
	// registered credential.
	err = updateRegistry(reg, func(m map[string]Identity) error {
		if err := nameConflict(m, id.Name, id.Role); err != nil {
			return err
		}
		m[id.Serial] = id
		return nil
	})
	if err != nil {
		return id, err
	}
	werr := os.MkdirAll(in.Out, 0o700)
	if werr == nil {
		werr = writeKey(filepath.Join(in.Out, BundleKey), key)
	}
	if werr == nil {
		werr = writePEM(filepath.Join(in.Out, BundleCert), "CERTIFICATE", der, 0o644)
	}
	if werr == nil {
		werr = writeFileAtomic(filepath.Join(in.Out, BundleCA), cab, 0o644)
	}
	if werr != nil {
		// No usable bundle: the registered credential is revoked again
		// (nobody holds its key; fail closed).
		Revoke(dir, id.Serial)
		return id, werr
	}
	return id, nil
}

// nameConflict refuses a name that the registry already knows under
// another role, revoked and expired entries included. Session ownership,
// team memberships and team-administrator rights are recorded by name, so
// a name stays bound to one role for good (rotation keeps the role; use a
// new name for another role).
func nameConflict(m map[string]Identity, name, role string) error {
	for _, x := range m {
		if x.Name == name && x.Role != role {
			return fmt.Errorf("the name %q is already registered with role %s; a name keeps its role (choose another name for a %s credential)", name, x.Role, role)
		}
	}
	return nil
}

// Revoke marks every credential of name (or the one with that serial) as
// revoked; the server rejects it on the next request.
func Revoke(dir, nameOrSerial string) (int, error) {
	n := 0
	err := updateRegistry(filepath.Join(dir, Registry), func(m map[string]Identity) error {
		for k, id := range m {
			if (id.Name == nameOrSerial || id.Serial == nameOrSerial) && !id.Revoked {
				id.Revoked, id.RevokedAt = true, time.Now().UTC()
				m[k] = id
				n++
			}
		}
		return nil
	})
	return n, err
}

// List returns the registry's identities, sorted by name and issue time.
func List(dir string) ([]Identity, error) {
	m, err := loadRegistry(filepath.Join(dir, Registry))
	if err != nil {
		return nil, err
	}
	out := make([]Identity, 0, len(m))
	for _, id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].IssuedAt.Before(out[j].IssuedAt)
	})
	return out, nil
}

var regMu sync.Mutex

func loadRegistry(name string) (map[string]Identity, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Version    int        `json:"version"`
		Identities []Identity `json:"identities"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	m := map[string]Identity{}
	for _, id := range doc.Identities {
		m[id.Serial] = id
	}
	return m, nil
}

func saveRegistry(name string, m map[string]Identity) error {
	ids := make([]Identity, 0, len(m))
	for _, id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].Serial < ids[j].Serial })
	b, err := json.MarshalIndent(map[string]any{"version": 1, "identities": ids}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(name, b, 0o600)
}

// updateRegistry is the registry's read-modify-write. Credentials are
// issued and revoked by separate CLI processes, so it holds an exclusive
// advisory lock on <registry>.lock (flock, across processes) besides the
// in-process mutex; the new registry replaces the old one atomically and
// durably (writeFileAtomic). Readers (the server) never take the lock:
// they see the old or the new file.
func updateRegistry(name string, f func(map[string]Identity) error) error {
	regMu.Lock()
	defer regMu.Unlock()
	unlock, err := lockRegistry(name)
	if err != nil {
		return err
	}
	defer unlock()
	return updateRegistryLocked(name, f)
}

func lockRegistry(name string) (func(), error) {
	lf, err := os.OpenFile(name+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(lf.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		lf.Close()
		return nil, fmt.Errorf("locking the credential registry: %w", err)
	}
	return func() {
		syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		lf.Close()
	}, nil
}

func updateRegistryLocked(name string, f func(map[string]Identity) error) error {
	m, err := loadRegistry(name)
	if errors.Is(err, os.ErrNotExist) {
		m, err = map[string]Identity{}, nil
	}
	if err != nil {
		return err
	}
	if err := f(m); err != nil {
		return err
	}
	return saveRegistry(name, m)
}

// ---------- authentication ----------

// Registered returns the registry entry of a credential serial as
// recorded (its own projects and permissions, without anything the server
// adds from organization state).
func (a *Authority) Registered(serial string) (Identity, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reload() != nil {
		return Identity{}, false
	}
	id, ok := a.ids[serial]
	return id, ok
}

// Authority authenticates TLS peers against the registry. The registry
// file is re-read when it changes, so issuing and revoking take effect
// without restarting the server.
type Authority struct {
	path  string
	mu    sync.Mutex
	mtime time.Time
	size  int64
	ids   map[string]Identity
	now   func() time.Time
}

// NewAuthority loads the registry of a PKI directory.
func NewAuthority(dir string) (*Authority, error) {
	a := &Authority{path: filepath.Join(dir, Registry), now: time.Now}
	if err := a.reload(); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *Authority) reload() error {
	fi, err := os.Stat(a.path)
	if err != nil {
		return err
	}
	if a.ids != nil && fi.ModTime().Equal(a.mtime) && fi.Size() == a.size {
		return nil
	}
	m, err := loadRegistry(a.path)
	if err != nil {
		return err
	}
	a.ids, a.mtime, a.size = m, fi.ModTime(), fi.Size()
	return nil
}

// Errors of Authenticate.
var (
	ErrNoCertificate = errors.New("no client certificate")
	ErrUnknown       = errors.New("credential is not registered on this server")
	ErrRevoked       = errors.New("credential has been revoked")
	ErrExpired       = errors.New("credential has expired")
	ErrMismatch      = errors.New("credential does not match its registration")
)

// Authenticate maps a verified peer certificate to its registered identity.
func (a *Authority) Authenticate(cert *x509.Certificate) (Identity, error) {
	if cert == nil {
		return Identity{}, ErrNoCertificate
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.reload(); err != nil {
		// Fail closed: an unreadable registry authorizes nobody.
		return Identity{}, fmt.Errorf("credential registry unavailable: %w", err)
	}
	id, ok := a.ids[hex.EncodeToString(cert.SerialNumber.Bytes())]
	switch {
	case !ok:
		return Identity{}, ErrUnknown
	case id.Revoked:
		return Identity{}, ErrRevoked
	case !a.now().Before(id.NotAfter) || !a.now().Before(cert.NotAfter):
		return Identity{}, ErrExpired
	}
	fp := sha256.Sum256(cert.Raw)
	role := ""
	if len(cert.Subject.OrganizationalUnit) == 1 {
		role = cert.Subject.OrganizationalUnit[0]
	}
	if hex.EncodeToString(fp[:]) != id.Fingerprint || cert.Subject.CommonName != id.Name || role != id.Role {
		return Identity{}, ErrMismatch
	}
	return id, nil
}

// ---------- TLS configuration ----------

func certPool(caFile string) (*x509.CertPool, error) {
	b, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("%s: no certificate", caFile)
	}
	return p, nil
}

// ServerTLS is the server's TLS configuration: TLS 1.3, client
// certificates required and verified against the CA.
func ServerTLS(dir string) (*tls.Config, error) {
	pool, err := certPool(filepath.Join(dir, CACert))
	if err != nil {
		return nil, err
	}
	if err := CheckKeyFile(filepath.Join(dir, ServerKey)); err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, ServerCert), filepath.Join(dir, ServerKey))
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}, nil
}

// ClientTLS is a client's (or worker's) TLS configuration: the server is
// verified against the CA, and the credential is presented.
func ClientTLS(caFile, certFile, keyFile, serverName string) (*tls.Config, error) {
	pool, err := certPool(caFile)
	if err != nil {
		return nil, err
	}
	if err := CheckKeyFile(keyFile); err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{cert}, ServerName: serverName}, nil
}

// CheckKeyFile refuses private keys other users can read.
func CheckKeyFile(name string) error {
	fi, err := os.Stat(name)
	if err != nil {
		return err
	}
	perm := fi.Mode().Perm()
	if perm&0o077 == 0 {
		return nil
	}
	// A Kubernetes Secret volume with fsGroup: root-owned, readable
	// by the Pod's own group only, never writable by it or by others.
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && perm&0o037 == 0 && st.Uid == 0 && int(st.Gid) == os.Getgid() && os.Getuid() != 0 {
		return nil
	}
	return fmt.Errorf("%s is readable by other users (mode %o); run: chmod 600 %s", name, perm, name)
}

// Describe summarizes a certificate file (diagnostics).
func Describe(certFile string) (name, role string, notAfter time.Time, err error) {
	b, err := os.ReadFile(certFile)
	if err != nil {
		return "", "", time.Time{}, err
	}
	p, _ := pem.Decode(b)
	if p == nil {
		return "", "", time.Time{}, errors.New("no certificate")
	}
	c, err := x509.ParseCertificate(p.Bytes)
	if err != nil {
		return "", "", time.Time{}, err
	}
	return c.Subject.CommonName, strings.Join(c.Subject.OrganizationalUnit, ","), c.NotAfter, nil
}

// Active reports whether name has at least one registered credential of
// role that is neither revoked nor expired (revoked workers receive
// no work and their classes are not offered).
func (a *Authority) Active(name, role string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reload() != nil {
		return false
	}
	now := a.now()
	for _, id := range a.ids {
		if id.Name == name && id.Role == role && !id.Revoked && now.Before(id.NotAfter) {
			return true
		}
	}
	return false
}

// Identities returns the registry's current credentials (identity
// listing for administrators).
func (a *Authority) Identities() []Identity {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reload() != nil {
		return nil
	}
	out := make([]Identity, 0, len(a.ids))
	for _, id := range a.ids {
		out = append(out, id)
	}
	slices.SortFunc(out, func(x, y Identity) int { return strings.Compare(x.Name+x.Serial, y.Name+y.Serial) })
	return out
}
