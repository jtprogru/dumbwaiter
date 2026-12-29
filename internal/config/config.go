// Package config loads and validates the dumbwaiter YAML configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"golang.org/x/net/http/httpguts"
)

type Config struct {
	Server Server `yaml:"server"`
	Log    Log    `yaml:"log"`
	// S3 is the default storage for every site that has no own s3 block.
	S3    S3     `yaml:"s3"`
	Sites []Site `yaml:"sites"`
}

type Server struct {
	HTTP  HTTP   `yaml:"http"`
	HTTPS *HTTPS `yaml:"https"`
	Admin Admin  `yaml:"admin"`
	// MaxInFlight caps matched requests across all sites and public listeners,
	// including body streaming. Excess requests are rejected without queuing.
	MaxInFlight int `yaml:"max_in_flight"`

	// ReadHeaderTimeout covers the request line and the headers only.
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	// ReadTimeout bounds the whole request, body included. It is what stops
	// a client from holding a connection by announcing a body and never
	// sending it: the body drain after the response has no other deadline.
	ReadTimeout time.Duration `yaml:"read_timeout"`
	// WriteIdleTimeout is refreshed before every write to the client. A
	// download that progresses slowly is never cut, a client that stopped
	// reading is dropped once it has read nothing for this long.
	WriteIdleTimeout time.Duration `yaml:"write_idle_timeout"`
	IdleTimeout      time.Duration `yaml:"idle_timeout"`
	// ShutdownDelay is how long the pod keeps serving after SIGTERM with
	// /readyz failing, so endpoints get updated before listeners close.
	ShutdownDelay   time.Duration `yaml:"shutdown_delay"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
}

type HTTP struct {
	Addr string `yaml:"addr"`
	// H2C enables HTTP/2 with prior knowledge on the plain listener.
	H2C bool `yaml:"h2c"`
	// RedirectToHTTPS answers every request on the plain listener with a
	// redirect to https. Requires server.https.
	RedirectToHTTPS bool `yaml:"redirect_to_https"`
}

type HTTPS struct {
	Addr string `yaml:"addr"`
	// PublicPort is the port clients connect to. It goes into Alt-Svc and
	// into http->https redirects, because in Kubernetes it usually differs
	// from the container port.
	PublicPort     int           `yaml:"public_port"`
	HTTP3          bool          `yaml:"http3"`
	Certificates   []Certificate `yaml:"certificates"`
	ReloadInterval time.Duration `yaml:"reload_interval"`
	// H3IdleTimeout closes a QUIC connection that carries no activity.
	// quic-go has no deadline for reading request headers, so this and
	// H3MaxIncomingStreams are what bounds a client that opens a stream and
	// never finishes it.
	H3IdleTimeout          time.Duration `yaml:"h3_idle_timeout"`
	H3HandshakeIdleTimeout time.Duration `yaml:"h3_handshake_idle_timeout"`
	// H3MaxIncomingStreams caps concurrent request streams per connection.
	H3MaxIncomingStreams int64 `yaml:"h3_max_incoming_streams"`
}

type Certificate struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

type Admin struct {
	Addr string `yaml:"addr"`
}

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	// Access turns the per-request log on or off. On by default.
	Access *bool `yaml:"access"`
}

// AccessEnabled reports whether per-request logging is on.
func (l Log) AccessEnabled() bool { return l.Access == nil || *l.Access }

// S3 is comparable on purpose: sites with equal settings share one client.
type S3 struct {
	Endpoint        string `yaml:"endpoint"`
	Region          string `yaml:"region"`
	PathStyle       bool   `yaml:"path_style"`
	AccessKeyID     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	// Timeout waits for the response headers.
	Timeout time.Duration `yaml:"timeout"`
	// ReadTimeout bounds the gap between two reads of the response body.
	// Without it a storage that sends headers and then stalls holds the
	// connection forever.
	ReadTimeout time.Duration `yaml:"read_timeout"`
}

type Site struct {
	Hosts  []string `yaml:"hosts"`
	Bucket string   `yaml:"bucket"`
	Prefix string   `yaml:"prefix"`
	Index  string   `yaml:"index"`
	// NotFound is an object served with status 404 when nothing else matched.
	NotFound string `yaml:"not_found"`
	// SPA serves the root index for missing paths without a file extension.
	SPA     bool              `yaml:"spa"`
	Headers map[string]string `yaml:"headers"`
	// DirectoryRedirect probes <path>/<index> after a miss on a slashless URL.
	// Nil preserves the default directory redirect behavior.
	DirectoryRedirect *bool `yaml:"directory_redirect"`
	// MaxInFlight is shared by every host alias of this site.
	MaxInFlight int `yaml:"max_in_flight"`
	// LookupTimeout covers the initial lookup and all fallbacks, but stops
	// before streaming a selected object's body to the client.
	LookupTimeout time.Duration `yaml:"lookup_timeout"`
	// S3 replaces the top-level s3 block for this site entirely.
	S3 *S3 `yaml:"s3"`
}

// DirectoryRedirectEnabled reports whether slashless directory lookups are enabled.
func (s Site) DirectoryRedirectEnabled() bool {
	return s.DirectoryRedirect == nil || *s.DirectoryRedirect
}

// Hosts returns all configured hosts, sorted. Handy for logs.
func (c *Config) Hosts() []string {
	var out []string
	for _, s := range c.Sites {
		out = append(out, s.Hosts...)
	}
	sort.Strings(out)
	return out
}

// Storage returns the effective S3 settings of the site.
func (s Site) Storage(def S3) S3 {
	if s.S3 != nil {
		return *s.S3
	}
	return def
}

// Load reads the file, expands ${VAR} references and validates the result.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

func Parse(raw []byte) (*Config, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	var cfg Config
	if root.Kind != 0 { // 0 means an empty file
		if err := expandEnv(&root); err != nil {
			return nil, err
		}
		// Node.Decode cannot reject unknown fields, so the expanded tree
		// goes through a strict decoder once more.
		expanded, err := yaml.Marshal(&root)
		if err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(expanded))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("parse config: %w", err)
		}
	}

	cfg.setDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnv substitutes ${VAR} in scalar values, never in comments. A bare
// $ stays as is, so header values with dollar signs survive.
func expandEnv(root *yaml.Node) error {
	var missing []string
	empty := make(map[yamlPosition]bool)
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "${") {
			n.Value = envRef.ReplaceAllStringFunc(n.Value, func(m string) string {
				name := envRef.FindStringSubmatch(m)[1]
				v, ok := os.LookupEnv(name)
				if !ok {
					missing = append(missing, name)
				}
				return v
			})
			if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
				// Let a plain scalar resolve again: port: ${PORT} is an int.
				n.Tag = ""
			}
			if n.Value == "" {
				empty[yamlPosition{n.Line, n.Column}] = true
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(root)
	if len(missing) > 0 {
		return fmt.Errorf("config references unset environment variables: %s", strings.Join(missing, ", "))
	}
	if len(empty) > 0 {
		return checkEmptyCredentials(root, empty)
	}
	return nil
}

type yamlPosition struct{ line, column int }

// Let YAML resolve merges and site aliases. Decode copies scalar nodes, so
// match their source positions before Marshal discards that information.
func checkEmptyCredentials(root *yaml.Node, empty map[yamlPosition]bool) error {
	type credentials struct {
		AccessKeyID     yaml.Node `yaml:"access_key_id"`
		SecretAccessKey yaml.Node `yaml:"secret_access_key"`
	}
	var fields struct {
		S3    credentials `yaml:"s3"`
		Sites []struct {
			S3 credentials `yaml:"s3"`
		} `yaml:"sites"`
	}
	if err := root.Decode(&fields); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	isEmpty := func(n *yaml.Node) bool {
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		return empty[yamlPosition{n.Line, n.Column}]
	}
	check := func(path string, s credentials) error {
		if isEmpty(&s.AccessKeyID) {
			return fmt.Errorf("%s.access_key_id: environment expansion produced an empty value", path)
		}
		if isEmpty(&s.SecretAccessKey) {
			return fmt.Errorf("%s.secret_access_key: environment expansion produced an empty value", path)
		}
		return nil
	}
	if err := check("s3", fields.S3); err != nil {
		return err
	}
	for i := range fields.Sites {
		if err := check(fmt.Sprintf("sites[%d].s3", i), fields.Sites[i].S3); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) setDefaults() {
	s := &c.Server
	setDefault(&s.HTTP.Addr, ":8080")
	setDefault(&s.Admin.Addr, "127.0.0.1:9090")
	setDefault(&s.MaxInFlight, 256)
	setDefault(&s.ReadHeaderTimeout, 10*time.Second)
	setDefault(&s.ReadTimeout, 30*time.Second)
	setDefault(&s.WriteIdleTimeout, 30*time.Second)
	setDefault(&s.IdleTimeout, 120*time.Second)
	setDefault(&s.ShutdownDelay, 5*time.Second)
	setDefault(&s.ShutdownTimeout, 30*time.Second)
	if s.HTTPS != nil {
		setDefault(&s.HTTPS.Addr, ":8443")
		setDefault(&s.HTTPS.PublicPort, 443)
		setDefault(&s.HTTPS.ReloadInterval, time.Minute)
		setDefault(&s.HTTPS.H3IdleTimeout, 30*time.Second)
		setDefault(&s.HTTPS.H3HandshakeIdleTimeout, 5*time.Second)
		setDefault(&s.HTTPS.H3MaxIncomingStreams, 100)
	}

	setDefault(&c.Log.Level, "info")
	setDefault(&c.Log.Format, "json")

	c.S3.setDefaults()
	for i := range c.Sites {
		site := &c.Sites[i]
		setDefault(&site.MaxInFlight, 64)
		setDefault(&site.LookupTimeout, 30*time.Second)
		setDefault(&site.Index, "index.html")
		site.Index = strings.TrimPrefix(site.Index, "/")
		site.NotFound = strings.TrimPrefix(site.NotFound, "/")
		site.Prefix = strings.Trim(site.Prefix, "/")
		if site.Prefix != "" {
			site.Prefix += "/"
		}
		for j, h := range site.Hosts {
			site.Hosts[j] = NormalizeHost(h)
		}
		if site.S3 != nil {
			site.S3.setDefaults()
		}
	}
}

func (s *S3) setDefaults() {
	setDefault(&s.Region, "us-east-1")
	setDefault(&s.Timeout, 30*time.Second)
	setDefault(&s.ReadTimeout, 30*time.Second)
	s.Endpoint = strings.TrimSuffix(s.Endpoint, "/")
}

func (c *Config) validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if c.Server.MaxInFlight < 1 {
		add("server.max_in_flight: must be positive")
	}

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level: unknown level %q", c.Log.Level)
	}
	switch c.Log.Format {
	case "json", "text":
	default:
		add("log.format: unknown format %q", c.Log.Format)
	}

	if https := c.Server.HTTPS; https != nil {
		if len(https.Certificates) == 0 {
			add("server.https.certificates: at least one certificate is required")
		}
		if https.H3MaxIncomingStreams < 1 {
			add("server.https.h3_max_incoming_streams: %d must be positive", https.H3MaxIncomingStreams)
		}
		for _, d := range []struct {
			name string
			val  time.Duration
		}{
			{"server.https.reload_interval", https.ReloadInterval},
			{"server.https.h3_idle_timeout", https.H3IdleTimeout},
			{"server.https.h3_handshake_idle_timeout", https.H3HandshakeIdleTimeout},
		} {
			if d.val < 0 {
				add("%s: must not be negative", d.name)
			}
		}
		for i, crt := range https.Certificates {
			if crt.Cert == "" || crt.Key == "" {
				add("server.https.certificates[%d]: both cert and key are required", i)
			}
		}
		if https.PublicPort < 1 || https.PublicPort > 65535 {
			add("server.https.public_port: %d is out of range", https.PublicPort)
		}
	} else if c.Server.HTTP.RedirectToHTTPS {
		add("server.http.redirect_to_https: requires server.https")
	}

	for _, d := range []struct {
		name string
		val  time.Duration
	}{
		{"server.read_header_timeout", c.Server.ReadHeaderTimeout},
		{"server.read_timeout", c.Server.ReadTimeout},
		{"server.write_idle_timeout", c.Server.WriteIdleTimeout},
		{"server.idle_timeout", c.Server.IdleTimeout},
		{"server.shutdown_delay", c.Server.ShutdownDelay},
		{"server.shutdown_timeout", c.Server.ShutdownTimeout},
	} {
		if d.val < 0 {
			add("%s: must not be negative", d.name)
		}
	}

	if len(c.Sites) == 0 {
		add("sites: at least one site is required")
	}
	seen := map[string]int{}
	for i, site := range c.Sites {
		p := fmt.Sprintf("sites[%d]", i)
		if site.MaxInFlight < 1 {
			add("%s.max_in_flight: must be positive", p)
		}
		if site.LookupTimeout < 0 {
			add("%s.lookup_timeout: must not be negative", p)
		}
		if len(site.Hosts) == 0 {
			add("%s.hosts: at least one host is required", p)
		}
		for _, h := range site.Hosts {
			if h == "" || strings.ContainsAny(h, "/:* ") {
				add("%s.hosts: invalid host %q, expected a bare domain name", p, h)
				continue
			}
			if prev, dup := seen[h]; dup {
				add("%s.hosts: %q is already used by sites[%d]", p, h, prev)
			}
			seen[h] = i
		}
		if site.Bucket == "" {
			add("%s.bucket: required", p)
		}
		if site.Index == "" || strings.HasSuffix(site.Index, "/") {
			add("%s.index: must be an object name like index.html", p)
		}
		headerNames := make(map[string]bool, len(site.Headers))
		for name, value := range site.Headers {
			if !httpguts.ValidHeaderFieldName(name) {
				add("%s.headers: invalid header name %q", p, name)
				continue
			}
			key := http.CanonicalHeaderKey(name)
			if headerNames[key] {
				add("%s.headers.%s: duplicate header name (case-insensitive)", p, key)
			}
			headerNames[key] = true
			if !httpguts.ValidHeaderFieldValue(value) {
				add("%s.headers.%s: invalid header value", p, key)
			}
			switch key {
			case "Content-Length", "Transfer-Encoding", "Connection":
				add("%s.headers.%s: managed by the HTTP server", p, key)
			}
		}
		where := "s3"
		if site.S3 != nil {
			where = p + ".s3"
		}
		storage := site.Storage(c.S3)
		if err := storage.validate(); err != nil {
			add("%s: %w", where, err)
		}
	}

	return errors.Join(errs...)
}

func (s *S3) validate() error {
	if s.Endpoint == "" {
		return errors.New("endpoint is required")
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("endpoint %q must be an http(s) URL", s.Endpoint)
	}
	if (s.AccessKeyID == "") != (s.SecretAccessKey == "") {
		return errors.New("access_key_id and secret_access_key must be set together")
	}
	for _, d := range []struct {
		name string
		val  time.Duration
	}{
		{"timeout", s.Timeout},
		{"read_timeout", s.ReadTimeout},
	} {
		if d.val < 0 {
			return fmt.Errorf("%s: must not be negative", d.name)
		}
	}
	return nil
}

// NormalizeHost lowercases a host and drops the port and the trailing dot.
func NormalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if i := strings.LastIndexByte(h, ':'); i != -1 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	return strings.TrimSuffix(h, ".")
}

func setDefault[T comparable](v *T, def T) {
	var zero T
	if *v == zero {
		*v = def
	}
}
