package feed

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Report gives an importer enough information to distinguish an empty or
// partially unsupported subscription from a successful replacement.
type Report struct {
	Duplicate int `json:"duplicate"`
	Skipped   int `json:"skipped"`
}

func Parse(data []byte, source string) ([]Node, error) {
	nodes, _, err := ParseWithReport(data, source)
	return nodes, err
}

func ParseWithReport(data []byte, source string) ([]Node, Report, error) {
	var report Report
	if len(data) > MaxBytes {
		return nil, report, errSize
	}
	if source == "" || len(source) > 256 || !clean(source) {
		return nil, report, errors.New("无效订阅标识")
	}
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if len(data) == 0 {
		return nil, report, errEmpty
	}
	if !bytes.ContainsAny(data, ":{[") {
		data = decode64(string(data))
	}
	if len(data) == 0 || !utf8.Valid(data) {
		return nil, report, errEmpty
	}
	capacity := min(bytes.Count(data, []byte("\n"))+1, MaxNodes)
	nodes := make([]Node, 0, capacity)
	seen := make(map[string]struct{}, capacity)
	count := 0
	add := func(p map[string]any) error {
		count++
		if count > MaxNodes {
			return errSize
		}
		n, ok := normalize(p, source)
		if !ok {
			report.Skipped++
			return nil
		}
		if _, dup := seen[n.ID]; dup {
			report.Duplicate++
			return nil
		}
		seen[n.ID] = struct{}{}
		nodes = append(nodes, n)
		return nil
	}

	// Do not treat the website URLs in a normal Clash file as URI records.
	text := string(data)
	first := firstLine(text)
	if scheme, _, ok := strings.Cut(first, "://"); ok && !strings.ContainsAny(scheme, " \t:{}[]") {
		for line := range strings.SplitSeq(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if len(line) > 16384 {
				return nil, report, errSize
			}
			if err := add(parseURI(line)); err != nil {
				return nil, report, err
			}
		}
	} else {
		// Reject pathological documents before the YAML parser allocates a tree.
		if strings.Count(text, "\n")+strings.Count(text, ",")+strings.Count(text, "[")+strings.Count(text, "{") > 256*1024 {
			return nil, report, errSize
		}
		var doc yaml.Node
		if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) != 1 {
			return nil, report, errEmpty
		}
		entries := doc.Content[0]
		if entries.Kind == yaml.MappingNode {
			for i := 0; i < len(entries.Content); i += 2 {
				if entries.Content[i].Value == "proxies" {
					entries = entries.Content[i+1]
					break
				}
			}
		}
		if entries.Kind != yaml.SequenceNode {
			return nil, report, errEmpty
		}
		if len(entries.Content) > MaxNodes {
			return nil, report, errSize
		}
		for _, entry := range entries.Content {
			p, _ := yamlValue(entry, 0).(map[string]any)
			if err := add(p); err != nil {
				return nil, report, err
			}
		}
	}
	if len(nodes) == 0 {
		return nil, report, errEmpty
	}
	return nodes, report, nil
}

func firstLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	return ""
}

// Ignore all top-level Clash settings and never expand aliases. Reading the
// scalar text also preserves numeric passwords, e.g. 001234.
func yamlValue(n *yaml.Node, depth int) any {
	if depth > 4 || len(n.Content) > 256 {
		return nil
	}
	switch n.Kind {
	case yaml.MappingNode:
		result := make(map[string]any, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || len(k.Value) > 80 || k.Value == "<<" {
				return nil
			}
			if _, dup := result[k.Value]; dup {
				return nil
			}
			if child := yamlValue(n.Content[i+1], depth+1); child != nil {
				result[k.Value] = child
			}
		}
		return result
	case yaml.SequenceNode:
		if len(n.Content) > 16 {
			return nil
		}
		result := make([]string, 0, len(n.Content))
		for _, item := range n.Content {
			val, ok := yamlValue(item, depth+1).(string)
			if !ok {
				return nil
			}
			result = append(result, val)
		}
		return result
	case yaml.ScalarNode:
		if len(n.Value) <= 8192 && n.ShortTag() != "!!null" && clean(n.Value) {
			return n.Value
		}
	}
	return nil
}

func clean(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	}) < 0
}

func str(p map[string]any, key string) string {
	switch x := p[key].(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}
func object(p map[string]any, key string) map[string]any {
	v, _ := p[key].(map[string]any)
	return v
}
func flag(s string) bool {
	switch strings.ToLower(s) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}
func copyText(out, in map[string]any, keys ...string) {
	for _, key := range keys {
		if v := str(in, key); v != "" && clean(v) && len(v) <= 8192 {
			out[key] = v
		}
	}
}
func copyFlags(out, in map[string]any, keys ...string) {
	for _, key := range keys {
		if v := str(in, key); v != "" {
			out[key] = flag(v)
		}
	}
}

func normalize(raw map[string]any, source string) (Node, bool) {
	var none Node
	kind := strings.ToLower(str(raw, "type"))
	if kind == "hy2" {
		kind = "hysteria2"
	}
	host := strings.ToLower(strings.TrimSpace(str(raw, "server")))
	port, err := strconv.Atoi(str(raw, "port"))
	if err != nil || port < 1 || port > 65535 || !publicHost(host) {
		return none, false
	}
	name := strings.TrimSpace(str(raw, "name"))
	if len(name) > 256 || !clean(name) || isNotice(name) {
		return none, false
	}
	if name == "" {
		name = strings.ToUpper(kind) + " " + strconv.Itoa(port)
	}
	// Copy only supported properties. Core-level options, outbound chaining,
	// local certificates, paths and plugin executable names stay untrusted.
	out := make(map[string]any, 12)
	out["type"], out["server"], out["port"] = kind, host, port
	switch kind {
	case "ss":
		if str(raw, "cipher") == "" || str(raw, "password") == "" {
			return none, false
		}
		copyText(out, raw, "cipher", "password")
		if plugin := str(raw, "plugin"); plugin != "" {
			opts := object(raw, "plugin-opts")
			safe := map[string]any{}
			switch plugin {
			case "obfs":
				copyText(safe, opts, "mode", "host")
			case "v2ray-plugin":
				copyText(safe, opts, "mode", "host", "path")
				copyFlags(safe, opts, "tls", "mux")
			default:
				return none, false
			}
			out["plugin"], out["plugin-opts"] = plugin, safe
		}
	case "ssr":
		if str(raw, "password") == "" || str(raw, "cipher") == "" || str(raw, "obfs") == "" || str(raw, "protocol") == "" {
			return none, false
		}
		copyText(out, raw, "cipher", "password", "obfs", "obfs-param", "protocol", "protocol-param")
	case "vmess", "vless", "trojan":
		if kind == "trojan" {
			if str(raw, "password") == "" {
				return none, false
			}
			copyText(out, raw, "password", "sni")
		} else {
			if str(raw, "uuid") == "" {
				return none, false
			}
			copyText(out, raw, "uuid", "servername")
			copyFlags(out, raw, "tls")
			if kind == "vmess" {
				alter, err := strconv.ParseUint(str(raw, "alterId"), 10, 16)
				if err != nil && str(raw, "alterId") != "" {
					return none, false
				}
				out["alterId"] = int(alter)
				out["cipher"] = "auto"
				copyText(out, raw, "cipher")
			} else {
				copyText(out, raw, "flow", "encryption")
				copyFlags(out, raw, "xudp", "packet-addr")
			}
		}
		if !copyTransport(out, raw) {
			return none, false
		}
	case "hysteria2":
		if str(raw, "password") == "" {
			return none, false
		}
		copyText(out, raw, "password", "up", "down", "obfs", "obfs-password", "sni")
	case "tuic":
		if str(raw, "token") == "" && (str(raw, "uuid") == "" || str(raw, "password") == "") {
			return none, false
		}
		copyText(out, raw, "uuid", "password", "token", "congestion-controller", "udp-relay-mode", "sni")
		copyFlags(out, raw, "disable-sni")
	case "http", "socks5":
		copyText(out, raw, "username", "password", "sni")
		copyFlags(out, raw, "tls")
	default:
		return none, false
	}
	for _, k := range []string{"password", "cipher", "uuid", "token"} {
		if val := str(raw, k); val != "" && (len(val) > 8192 || !clean(val)) {
			return none, false
		}
	}
	if kind != "ss" && kind != "ssr" {
		// No client certificates, certificate paths, root overrides, insecure
		// switches or caller-supplied certificate fingerprints are accepted.
		// client-fingerprint is a named ClientHello preset only.
		switch preset := strings.ToLower(str(raw, "client-fingerprint")); preset {
		case "chrome", "firefox", "safari", "ios", "edge", "qq", "360", "android", "random", "randomized":
			out["client-fingerprint"] = preset
		}
		if alpn, ok := raw["alpn"].([]string); ok && len(alpn) > 0 {
			out["alpn"] = alpn
		}
	}
	udp := kind == "hysteria2" || kind == "tuic" || kind != "http" && flag(str(raw, "udp"))
	if kind != "http" {
		out["udp"] = udp
	}
	copyFlags(out, raw, "tfo", "mptcp")
	// Map keys are sorted by encoding/json. The display name is deliberately
	// excluded, so an airport renaming a node does not cancel a manual pin.
	identity, _ := json.Marshal([]any{source, out})
	digest := sha256.Sum256(identity)
	id := base64.RawURLEncoding.EncodeToString(digest[:18])
	if sensitiveName(name, raw) {
		name = "节点 " + id[:6]
	}
	out["name"] = name
	region, city, rate := classify(name)
	return Node{ID: id, Name: name, Source: source, Region: region, City: city, Type: kind, UDP: udp, Rate: rate, Proxy: out}, true
}

func copyTransport(out, in map[string]any) bool {
	network := str(in, "network")
	switch network {
	case "", "tcp":
	case "ws", "httpupgrade":
		opt := object(in, "ws-opts")
		safe := map[string]any{}
		copyText(safe, opt, "path", "early-data-header-name")
		if n, err := strconv.ParseUint(str(opt, "max-early-data"), 10, 16); err == nil {
			safe["max-early-data"] = int(n)
		}
		copyFlags(safe, opt, "v2ray-http-upgrade", "v2ray-http-upgrade-fast-open")
		if network == "httpupgrade" {
			network = "ws"
			safe["v2ray-http-upgrade"] = true
		}
		if host := object(opt, "headers"); host != nil {
			for k, v := range host {
				if strings.EqualFold(k, "Host") {
					if h, ok := v.(string); ok && clean(h) {
						safe["headers"] = map[string]any{"Host": h}
					}
				}
			}
		}
		out["network"], out["ws-opts"] = network, safe
	case "grpc":
		safe := map[string]any{}
		copyText(safe, object(in, "grpc-opts"), "grpc-service-name")
		out["network"], out["grpc-opts"] = network, safe
	case "h2":
		safe := map[string]any{}
		opts := object(in, "h2-opts")
		copyText(safe, opts, "path")
		if hosts, ok := opts["host"].([]string); ok {
			safe["host"] = hosts
		}
		out["network"], out["h2-opts"] = network, safe
	default:
		return false
	}
	if opts := object(in, "reality-opts"); opts != nil {
		safe := map[string]any{}
		copyText(safe, opts, "public-key", "short-id")
		if safe["public-key"] == nil {
			return false
		}
		out["reality-opts"] = safe
	}
	return true
}
