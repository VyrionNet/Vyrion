package agents

// Polite, safe web access for agents that learn from the internet.
//
//   - Only http(s); addresses on this computer or the local network are refused
//     (checked before the request and again when connecting), so a web page
//     cannot make the node fetch from your router or other devices.
//   - Ordinary web pages: robots.txt is honoured and each site gets at most one
//     request per second. Public APIs (Wikipedia, GitHub, …) are used as
//     documented, within their free limits.
//   - Size limits on everything downloaded; only text formats are read.

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	learnUA         = "VyrionAgentLearner/1.0 (+https://github.com/VyrionNet/Vyrion)"
	robotsToken     = "vyrionagentlearner"
	maxPageDownload = 3 << 20
	maxAPIDownload  = 8 << 20
)

// WebClient fetches pages and API results for learning.
type WebClient struct {
	HTTP         *http.Client
	AllowPrivate bool              // tests only: allow 127.0.0.1 etc.
	Endpoints    map[string]string // API base URLs (overridable for tests)
	Keys         func() LearnKeys

	mu      sync.Mutex
	robots  map[string]robotsRules
	lastHit map[string]time.Time
}

var defaultEndpoints = map[string]string{
	"wikipedia": "https://%s.wikipedia.org",
	"github":    "https://api.github.com",
	"coingecko": "https://api.coingecko.com",
	"cmc":       "https://pro-api.coinmarketcap.com",
	"gdelt":     "https://api.gdeltproject.org",
	"archive":   "https://archive.org",
	"openalex":  "https://api.openalex.org",
	"arxiv":     "https://export.arxiv.org",
	"brave":     "https://api.search.brave.com",
	"google":    "https://www.googleapis.com",
}

func (w *WebClient) endpoint(name string) string {
	if v, ok := w.Endpoints[name]; ok {
		return strings.TrimRight(v, "/")
	}
	return defaultEndpoints[name]
}

func (w *WebClient) keys() LearnKeys {
	if w.Keys == nil {
		return LearnKeys{}
	}
	return w.Keys()
}

// badIP: loopback, private, link-local, CGNAT, multicast, unspecified.
func badIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil && (v4[0] == 100 && v4[1]&0xC0 == 64 || v4[0] == 0) { // 100.64/10, 0/8
		return true
	}
	return false
}

func proxyHosts() map[string]bool {
	m := map[string]bool{}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if v := os.Getenv(k); v != "" {
			if u, err := url.Parse(v); err == nil && u.Host != "" {
				m[u.Host] = true
			}
		}
	}
	return m
}

func (w *WebClient) client() *http.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.HTTP != nil {
		return w.HTTP
	}
	proxies := proxyHosts()
	d := &net.Dialer{Timeout: 15 * time.Second, Control: func(network, address string, c syscall.RawConn) error {
		if w.AllowPrivate || proxies[address] { // the configured proxy is trusted
			return nil
		}
		host, _, _ := net.SplitHostPort(address)
		if ip := net.ParseIP(host); ip != nil && badIP(ip) {
			return fmt.Errorf("refusing to connect to %s (local or private address)", host)
		}
		return nil
	}}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: d.DialContext, TLSHandshakeTimeout: 15 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second, MaxIdleConnsPerHost: 2}
	w.HTTP = &http.Client{Transport: tr, Timeout: 40 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return w.checkURL(r.Context(), r.URL)
	}}
	return w.HTTP
}

// checkURL refuses non-web schemes and hosts that resolve to local addresses.
func (w *WebClient) checkURL(ctx context.Context, u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http(s) links can be learned from (%s)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("link has no host")
	}
	if w.AllowPrivate {
		return nil
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") {
		return errors.New("refusing a local address")
	}
	if ip := net.ParseIP(host); ip != nil {
		if badIP(ip) {
			return errors.New("refusing a local or private address")
		}
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(rctx, host)
	if err != nil {
		if len(proxyHosts()) > 0 { // behind a proxy, names may only resolve there
			return nil
		}
		return fmt.Errorf("cannot resolve %s", host)
	}
	for _, ip := range ips {
		if badIP(ip.IP) {
			return fmt.Errorf("refusing %s: it points to a local or private address", host)
		}
	}
	return nil
}

type fetched struct {
	Body  []byte
	Type  string
	Final string
}

// get downloads a URL. page=true applies robots.txt and per-site pacing.
func (w *WebClient) get(ctx context.Context, raw string, page bool, hdr map[string]string) (fetched, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return fetched{}, fmt.Errorf("bad link: %w", err)
	}
	if err := w.checkURL(ctx, u); err != nil {
		return fetched{}, err
	}
	limit := int64(maxAPIDownload)
	if page {
		limit = maxPageDownload
		if !w.robotsAllowed(ctx, u) {
			return fetched{}, errRobots
		}
		w.pace(u.Host)
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("User-Agent", learnUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,application/json,application/xml;q=0.9,*/*;q=0.5")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := w.client().Do(req)
	if err != nil {
		return fetched{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		return fetched{}, fmt.Errorf("%s: rate limited, try later", u.Host)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fetched{}, httpErr{resp.StatusCode, u.Host}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fetched{}, err
	}
	if int64(len(b)) > limit {
		b = b[:limit]
	}
	return fetched{Body: b, Type: strings.ToLower(resp.Header.Get("Content-Type")), Final: resp.Request.URL.String()}, nil
}

type httpErr struct {
	code int
	host string
}

func (e httpErr) Error() string { return fmt.Sprintf("%s answered HTTP %d", e.host, e.code) }

var errRobots = errors.New("the site's robots.txt asks automated agents not to read this page")

func (w *WebClient) pace(host string) {
	w.mu.Lock()
	if w.lastHit == nil {
		w.lastHit = map[string]time.Time{}
	}
	wait := time.Until(w.lastHit[host].Add(time.Second))
	w.lastHit[host] = time.Now().Add(max(wait, 0))
	w.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

// ---- robots.txt (RFC 9309, the common subset) ---------------------------------------

type robotsRule struct {
	allow bool
	path  string
}

type robotsRules struct {
	rules   []robotsRule
	all     bool // allow everything
	none    bool // disallow everything
	fetched time.Time
}

func (w *WebClient) robotsAllowed(ctx context.Context, u *url.URL) bool {
	key := u.Scheme + "://" + u.Host
	w.mu.Lock()
	if w.robots == nil {
		w.robots = map[string]robotsRules{}
	}
	r, ok := w.robots[key]
	w.mu.Unlock()
	if !ok || time.Since(r.fetched) > 12*time.Hour {
		r = w.fetchRobots(ctx, key)
		w.mu.Lock()
		w.robots[key] = r
		w.mu.Unlock()
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return r.allows(path)
}

func (w *WebClient) fetchRobots(ctx context.Context, base string) robotsRules {
	now := time.Now()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/robots.txt", nil)
	req.Header.Set("User-Agent", learnUA)
	resp, err := w.client().Do(req)
	if err != nil {
		return robotsRules{none: true, fetched: now} // unreachable: assume disallowed
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return robotsRules{all: true, fetched: now}
	}
	if resp.StatusCode != 200 {
		return robotsRules{none: true, fetched: now}
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	r := parseRobots(string(b), robotsToken)
	r.fetched = now
	return r
}

// parseRobots picks the group for agent (or "*") and returns its rules.
func parseRobots(txt, agent string) robotsRules {
	type group struct {
		agents []string
		rules  []robotsRule
	}
	var groups []*group
	var cur *group
	lastWasAgent := false
	for _, line := range strings.Split(txt, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if cur == nil || !lastWasAgent {
				cur = &group{}
				groups = append(groups, cur)
			}
			cur.agents = append(cur.agents, strings.ToLower(v))
			lastWasAgent = true
		case "allow", "disallow":
			lastWasAgent = false
			if cur != nil && (v != "" || k == "allow") {
				cur.rules = append(cur.rules, robotsRule{allow: k == "allow", path: v})
			}
		default:
			lastWasAgent = false
		}
	}
	var star *group
	for _, g := range groups {
		for _, a := range g.agents {
			if a != "*" && strings.Contains(agent, a) {
				return robotsRules{rules: g.rules}
			}
			if a == "*" && star == nil {
				star = g
			}
		}
	}
	if star != nil {
		return robotsRules{rules: star.rules}
	}
	return robotsRules{all: true}
}

func (r robotsRules) allows(path string) bool {
	if r.all {
		return true
	}
	if r.none {
		return false
	}
	best, allow := -1, true
	for _, rule := range r.rules {
		if rule.path == "" {
			continue
		}
		if robotsMatch(rule.path, path) {
			l := len(rule.path)
			if l > best || (l == best && rule.allow) {
				best, allow = l, rule.allow
			}
		}
	}
	return allow
}

// robotsMatch supports '*' (any run of characters) and a trailing '$' (end).
func robotsMatch(pattern, path string) bool {
	anchored := strings.HasSuffix(pattern, "$")
	pattern = strings.TrimSuffix(pattern, "$")
	if len(pattern) > 512 {
		pattern = pattern[:512]
	}
	return globPrefix(pattern, path, anchored)
}

// globPrefix reports whether pattern p ('*' = any run) matches a prefix of
// s (all of s when anchored). Greedy matching with one backtrack point: time
// is linear in len(p)*len(s) at worst, whatever the pattern.
func globPrefix(p, s string, anchored bool) bool {
	pi, si := 0, 0
	star, mark := -1, 0
	for {
		if pi == len(p) {
			if !anchored || si == len(s) {
				return true
			}
		} else if p[pi] == '*' {
			for pi < len(p) && p[pi] == '*' {
				pi++
			}
			if pi == len(p) {
				return true
			}
			star, mark = pi, si
			continue
		} else if si < len(s) && p[pi] == s[si] {
			pi, si = pi+1, si+1
			continue
		}
		if star < 0 || mark >= len(s) {
			return false
		}
		mark++
		pi, si = star, mark
	}
}

// ---- HTML to text -------------------------------------------------------------------

var (
	reDrop    = regexp.MustCompile(`(?is)<!--.*?-->|<(script|style|noscript|svg|template|iframe|canvas|select|button)\b.*?</(script|style|noscript|svg|template|iframe|canvas|select|button)\s*>`)
	reChrome  = regexp.MustCompile(`(?is)<(nav|footer|header|aside|form)\b.*?</(nav|footer|header|aside|form)\s*>`)
	reTitle   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reMain    = regexp.MustCompile(`(?is)<(article|main)\b[^>]*>(.*)</(article|main)\s*>`)
	reBlock   = regexp.MustCompile(`(?i)</?(p|div|section|h[1-6]|tr|table|ul|ol|blockquote|pre|article|main|dl|dt|dd|figure|figcaption|center)\b[^>]*>`)
	reBr      = regexp.MustCompile(`(?i)<br\s*/?>`)
	reLi      = regexp.MustCompile(`(?i)<li\b[^>]*>`)
	reTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpaces  = regexp.MustCompile(`[ \t\f\v\x{00a0}]+`)
	reManyNL  = regexp.MustCompile(`\n{3,}`)
	reWordish = regexp.MustCompile(`\p{L}{2,}`)
)

// htmlToText extracts the readable text and title of an HTML page.
func htmlToText(s string) (title, text string) {
	if m := reTitle.FindStringSubmatch(s); m != nil {
		title = strings.TrimSpace(reSpaces.ReplaceAllString(html.UnescapeString(reTag.ReplaceAllString(m[1], "")), " "))
	}
	s = reDrop.ReplaceAllString(s, " ")
	if m := reMain.FindStringSubmatch(s); m != nil && len(reTag.ReplaceAllString(m[2], "")) > 400 {
		s = m[2]
	}
	s = reChrome.ReplaceAllString(s, " ")
	s = reBr.ReplaceAllString(s, "\n")
	s = reLi.ReplaceAllString(s, "\n\n- ")
	s = reBlock.ReplaceAllString(s, "\n\n")
	s = html.UnescapeString(reTag.ReplaceAllString(s, " "))
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n\n") {
		lines := strings.Split(para, "\n")
		for i := range lines {
			lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(lines[i], " "))
		}
		p := strings.TrimSpace(strings.Join(lines, " "))
		if len(reWordish.FindAllString(p, 5)) >= 4 { // drop menus, buttons, crumbs
			out = append(out, p)
		}
	}
	text = reManyNL.ReplaceAllString(strings.Join(out, "\n\n"), "\n\n")
	return title, text
}

// pageText turns a downloaded page into plain text (HTML, plain text or JSON).
func pageText(f fetched) (title, text string, err error) {
	t := f.Type
	switch {
	case strings.Contains(t, "html") || (t == "" && strings.Contains(strings.ToLower(string(f.Body[:min(len(f.Body), 600)])), "<html")):
		title, text = htmlToText(string(f.Body))
	case strings.HasPrefix(t, "text/plain") || strings.Contains(t, "markdown"):
		text = string(f.Body)
	case strings.Contains(t, "json"):
		text = string(f.Body)
	default:
		return "", "", fmt.Errorf("unsupported content (%s); only web pages and text can be learned", strings.Split(t, ";")[0])
	}
	text = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= ' ' && r != 0x7f {
			return r
		}
		return -1
	}, text))
	return title, text, nil
}
