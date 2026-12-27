package feed

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
)

func decode64(s string) []byte {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	encoding := base64.RawStdEncoding
	if strings.ContainsAny(s, "-_") {
		encoding = base64.RawURLEncoding
	}
	b, err := encoding.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}

func parseURI(line string) map[string]any {
	scheme, rest, ok := strings.Cut(line, "://")
	if !ok {
		return nil
	}
	kind := strings.ToLower(scheme)
	if kind == "vmess" && !strings.Contains(rest, "@") {
		return parseVMess(rest)
	}
	if kind == "ss" && !strings.Contains(rest, "@") {
		encoded, fragment, _ := strings.Cut(rest, "#")
		raw := string(decode64(encoded))
		credentials, server, ok := strings.Cut(raw, "@")
		if !ok {
			return nil
		}
		line = "ss://" + base64.RawURLEncoding.EncodeToString([]byte(credentials)) + "@" + server + "#" + fragment
	}
	if kind == "ssr" {
		return parseSSR(rest)
	}
	u, err := url.Parse(line)
	if err != nil || u.User == nil {
		return nil
	}
	name := u.Fragment
	if !clean(name) {
		return nil
	}
	p := make(map[string]any, 12)
	p["type"], p["server"], p["port"], p["name"], p["udp"] = kind, u.Hostname(), u.Port(), name, true
	q := u.Query()
	user := u.User.Username()
	pass, hasPass := u.User.Password()
	p["sni"] = q.Get("sni")
	if alpn := q.Get("alpn"); alpn != "" && clean(alpn) {
		p["alpn"] = strings.Split(alpn, ",")
	}
	switch kind {
	case "ss":
		if !hasPass {
			user, pass, _ = strings.Cut(string(decode64(user)), ":")
		}
		p["cipher"], p["password"] = user, pass
		if s := q.Get("plugin"); s != "" {
			plugin, args, _ := strings.Cut(s, ";")
			opts := map[string]any{}
			for part := range strings.SplitSeq(args, ";") {
				k, v, exists := strings.Cut(part, "=")
				if !exists {
					v = "true"
				}
				switch k {
				case "obfs":
					k = "mode"
				case "obfs-host":
					k = "host"
				}
				opts[k] = v
			}
			if plugin == "obfs-local" {
				plugin = "obfs"
			}
			p["plugin"], p["plugin-opts"] = plugin, opts
		}
	case "trojan", "vless", "vmess":
		if kind == "trojan" {
			p["password"] = user
		} else {
			p["uuid"], p["flow"], p["servername"] = user, q.Get("flow"), q.Get("sni")
			p["tls"] = q.Get("security") == "tls" || q.Get("security") == "reality"
			if enc := q.Get("encryption"); enc != "" && enc != "none" {
				p["encryption"] = enc
			}
		}
		p["client-fingerprint"] = q.Get("fp")
		if q.Get("security") == "reality" {
			p["reality-opts"] = map[string]any{"public-key": q.Get("pbk"), "short-id": q.Get("sid")}
		}
		transport(p, q.Get("type"), q.Get("host"), q.Get("path"), q.Get("serviceName"))
	case "hysteria2", "hy2":
		if hasPass {
			user += ":" + pass
		}
		p["password"], p["obfs"], p["obfs-password"] = user, q.Get("obfs"), q.Get("obfs-password")
		if u.Port() == "" {
			p["port"] = 443
		}
	case "tuic":
		if hasPass {
			p["uuid"], p["password"] = user, pass
		} else {
			p["token"] = user
		}
		p["congestion-controller"], p["udp-relay-mode"] = q.Get("congestion_control"), q.Get("udp_relay_mode")
	case "socks5", "socks":
		p["type"], p["username"], p["password"] = "socks5", user, pass
	default:
		return nil
	}
	return p
}

func transport(p map[string]any, net, host, path, service string) {
	p["network"] = net
	switch net {
	case "ws", "httpupgrade":
		opts := map[string]any{"path": path}
		if host != "" {
			opts["headers"] = map[string]any{"Host": host}
		}
		p["ws-opts"] = opts
	case "grpc":
		if service == "" {
			service = path
		}
		p["grpc-opts"] = map[string]any{"grpc-service-name": service}
	case "h2":
		opts := map[string]any{"path": path}
		if host != "" && clean(host) {
			opts["host"] = strings.Split(host, ",")
		}
		p["h2-opts"] = opts
	}
}

func parseVMess(rest string) map[string]any {
	var rec map[string]any
	if json.Unmarshal(decode64(rest), &rec) != nil {
		return nil
	}
	sni := str(rec, "sni")
	if sni == "" {
		sni = str(rec, "host")
	}
	p := map[string]any{"type": "vmess", "udp": true, "name": str(rec, "ps"), "server": str(rec, "add"),
		"port": str(rec, "port"), "uuid": str(rec, "id"), "alterId": str(rec, "aid"),
		"cipher": str(rec, "scy"), "tls": str(rec, "tls") == "tls", "servername": sni,
		"client-fingerprint": str(rec, "fp")}
	transport(p, str(rec, "net"), str(rec, "host"), str(rec, "path"), "")
	return p
}

func parseSSR(rest string) map[string]any {
	raw, query, _ := strings.Cut(string(decode64(rest)), "/?")
	fields := strings.Split(raw, ":")
	if len(fields) != 6 {
		return nil
	}
	q := strings.Split(query, "&")
	p := map[string]any{"type": "ssr", "server": fields[0], "port": fields[1], "protocol": fields[2],
		"cipher": fields[3], "obfs": fields[4], "password": string(decode64(fields[5])), "udp": true}
	for _, pair := range q {
		k, v, _ := strings.Cut(pair, "=")
		switch k {
		case "remarks":
			p["name"] = string(decode64(v))
		case "obfsparam":
			p["obfs-param"] = string(decode64(v))
		case "protoparam":
			p["protocol-param"] = string(decode64(v))
		}
	}
	return p
}
