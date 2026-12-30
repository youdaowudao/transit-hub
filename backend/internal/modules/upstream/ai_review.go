package upstream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const reviewPath = RequestDiagnosticPath + "/review"

var unavailableReview = errors.New("复查专用身份或通道不可用，请由运维检查工作区绑定和专用证书")
var reviewLocator = regexp.MustCompile(`^rv_[0-9a-f]{32}$`)

func ValidReviewID(s string) bool { return reviewLocator.MatchString(s) }

// ReviewIdentity builds a dedicated TLS transport per authorized workspace.
// Neither the shared administrator client nor environment proxies can use it.
func ReviewIdentity(root, workspace string) (http.RoundTripper, error) {
	if !filepath.IsAbs(root) || !filepath.IsLocal(workspace) || filepath.Base(workspace) != workspace || workspace == "." {
		return nil, unavailableReview
	}
	parent, err := os.OpenRoot(root)
	if err != nil {
		return nil, unavailableReview
	}
	defer parent.Close()
	if entry, err := parent.Lstat(workspace); err != nil || !entry.IsDir() {
		return nil, unavailableReview
	}
	dir, err := parent.OpenRoot(workspace)
	if err != nil {
		return nil, unavailableReview
	}
	defer dir.Close()
	read := func(name string) ([]byte, error) {
		stat, err := dir.Lstat(name)
		if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 || stat.Size() > 1<<20 {
			return nil, unavailableReview
		}
		return dir.ReadFile(name)
	}
	if info, err := dir.Stat("."); err != nil || info.Mode().Perm() != 0700 {
		return nil, unavailableReview
	}
	cert, err := read("client.crt")
	if err != nil {
		return nil, unavailableReview
	}
	key, err := read("client.key")
	if err != nil {
		return nil, unavailableReview
	}
	defer clear(key)
	identity, err := tls.X509KeyPair(cert, key)
	if err != nil || identity.Leaf == nil || time.Now().Before(identity.Leaf.NotBefore) || !time.Now().Before(identity.Leaf.NotAfter) {
		return nil, unavailableReview
	}
	ca, err := read("server-ca.pem")
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, unavailableReview
	}
	return newReviewTransport(roots, identity), nil
}

func newReviewTransport(roots *x509.CertPool, identity tls.Certificate) *http.Transport {
	return &http.Transport{
		DialTLSContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialReviewTLS(ctx, network, address, roots, identity)
		},
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10,
	}
}

// A server which omits the client certificate request must never see the
// administrator authorization or review headers, even with a valid server CA.
func dialReviewTLS(ctx context.Context, network, addr string, roots *x509.CertPool, identity tls.Certificate) (net.Conn, error) {
	requested := false
	dialer := tls.Dialer{Config: &tls.Config{
		RootCAs: roots, MinVersion: tls.VersionTLS12,
		GetClientCertificate: func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			if info.SupportsCertificate(&identity) != nil {
				return nil, unavailableReview
			}
			requested = true
			return &identity, nil
		},
	}}
	conn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, unavailableReview
	}
	if !requested {
		conn.Close()
		return nil, unavailableReview
	}
	return conn, nil
}

// ReadAIReview has one pinned GET and no fallback through AIMainRead. The
// service identity supplements the original authorized Sub2API subject.
func (slots *AIReadSlots) ReadAIReview(ctx context.Context, transport http.RoundTripper, session Session, reviewID, cursor string, allowed func(context.Context) bool) (int, []byte, error) {
	base, err := url.Parse(session.BaseURL)
	if err != nil || transport == nil || slots == nil || allowed == nil || session.Platform != PlatformSub2API || !session.IsAuthenticated() ||
		base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.RawPath != "" || base.Path != "" && base.Path != "/" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" ||
		!reviewLocator.MatchString(reviewID) || cursor != "" && (!ValidDiagnosticCursor(cursor) || reviewLocator.MatchString(cursor)) {
		return 0, nil, unavailableReview
	}
	release, err := slots.acquire(ctx, true)
	if err != nil {
		return 0, nil, err
	}
	defer release()
	if !allowed(ctx) {
		return http.StatusForbidden, nil, nil
	}
	base.Path = reviewPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return 0, nil, unavailableReview
	}
	opts := adminAuthOptions(session)
	switch {
	case opts.AdminAPIKey != "":
		req.Header.Set("X-Api-Key", opts.AdminAPIKey)
	case opts.AccessToken != "" && (opts.TokenType == "" || strings.EqualFold(opts.TokenType, "Bearer")):
		req.Header.Set("Authorization", "Bearer "+opts.AccessToken)
	default:
		return 0, nil, unavailableReview
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("X-Request-Diagnostics-Review", reviewID)
	if cursor != "" {
		req.Header.Set("X-Request-Diagnostics-Cursor", cursor)
	}
	// One RoundTrip: no cookie jar, redirects, retries, debug tracing or logs.
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return 0, nil, unavailableReview
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil, nil
	}
	noStore := false
	for _, value := range resp.Header.Values("Cache-Control") {
		for _, directive := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(directive), "no-store") {
				noStore = true
			}
		}
	}
	media, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") ||
		!noStore || resp.ContentLength > 1<<20 || resp.Header.Get("Content-Encoding") != "" {
		return 0, nil, unavailableReview
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return 0, nil, unavailableReview
	}
	return resp.StatusCode, data, nil
}
