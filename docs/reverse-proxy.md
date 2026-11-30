# Reverse proxy

bark-gate does not terminate TLS. Put any reverse proxy in front of it. This
page lists what the proxy must do, then gives tested examples for Caddy and
nginx. For other proxies (Traefik, HAProxy, Cloudflare Tunnel, ...), check
each requirement against your configuration.

## Requirements

### Routing

1. **Send only bark-gate's paths to bark-gate:** `/push/`, `/heartbeat`, and
   optionally `/healthz`.
2. **Never expose bark-server's push endpoints.** Anyone who knows the prefix
   can push through bark-server's `/<prefix>/push`, its legacy
   `/<prefix>/<device_key>/...` paths, and `/<prefix>/mcp` (bark-server
   v2.2.9 and later), bypassing bark-gate entirely. Never forward
   `/<prefix>/*` as a whole. If the Bark app must register over the public
   network, allow only these paths and return 404 for everything else:
   - `/<prefix>/register` (POST, and GET for older apps)
   - `/<prefix>/register/<device_key>` (GET)
   - `/<prefix>/ping` (GET)

   Safer still: do not expose bark-server at all, and register devices over a
   VPN or local network.
3. **Keep bark-server on loopback or a private network** so it cannot be
   reached around the proxy.
4. **Forward paths unchanged.** Do not strip or rewrite prefixes.

### Logging

5. **Log the path, never the query.** A url-mode GET carries the token in `k`
   *and* the push content in `title` and `body`. Removing only `k` still logs
   the content.
6. **Scrub every log the proxy writes, not only the access log.** Error logs
   often contain the full request URI:
   - Caddy's site-level `log` filters do not apply to its error log
     (`http.log.error`); add the same filter to the default logger.
   - nginx writes the full request line and upstream URL to `error_log` at
     level `error` (for example when bark-gate is down), and cannot filter it.
     Set that server's `error_log` to `crit`, and accept losing those
     diagnostics, or treat the error log as secret.
   - A CDN or WAF in front keeps its own logs too.
7. **Never log `Authorization`.** Caddy redacts it by default; do not enable
   `log_credentials`. In nginx, do not put `$http_authorization` in a log
   format.

Url tokens can still leak at the proxy layer in ways no config fully
prevents. Prefer header tokens wherever the client allows it.

### Requests

8. **Pass `Authorization` through unchanged.** Do not add proxy basic auth on
   bark-gate paths; it uses the same header.
9. **Allow bodies of at least 16 KiB.**
10. **Set the proxy's read timeout above `upstream.timeout`.** Otherwise the
    proxy answers 504 while the push still succeeds, the sender retries, and
    the phone gets the push twice.
11. **Do not cache or retry push requests.** A GET push is idempotent in HTTP
    terms, so caches and retry logic may treat it as safe. bark-gate sends
    `Cache-Control: no-store` on every response, but do not configure caching
    or upstream retries for these paths either.
12. **Restrict source addresses here, if needed.** bark-gate ignores
    `X-Forwarded-For` and makes no decision by client IP.

## Caddy

Tested 2026-11-30 with Caddy v2.11.9 (`caddy:2` image): every allowlisted
path reached the right backend unchanged, every other bark-server path
returned 404 (including `../`, `%2e%2e` and `%2f` traversal attempts), and no
token or push content appeared in the access log or the error log with the
upstream down.

```caddyfile
{
	# Scrubs Caddy's own logs, including http.log.error, which the site-level
	# filter below does not reach.
	log default {
		format filter {
			request>uri regexp "\?.*$" ""
		}
	}
}

push.example.com {
	log {
		output file /var/log/caddy/push.example.com.log
		format filter {
			request>uri regexp "\?.*$" ""
		}
	}

	@gate path /push/* /heartbeat /healthz
	handle @gate {
		reverse_proxy 127.0.0.1:8090
	}

	# Remove this block if devices register over a private network instead.
	@register path /EXAMPLEPREFIX/register /EXAMPLEPREFIX/register/* /EXAMPLEPREFIX/ping
	handle @register {
		reverse_proxy 127.0.0.1:8081
	}

	handle {
		respond 404
	}
}
```

Caddy's path matcher is case-insensitive, so `/EXAMPLEPREFIX/REGISTER` also
reaches bark-server's registration endpoint. This exposes nothing beyond the
allowlist.

## nginx

Tested 2026-11-30 with nginx 1.31.10 (`nginx:mainline` image), with the same
checks and results as Caddy. The TLS lines are standard nginx configuration
and were not part of the test.

```nginx
# In the http block.
log_format bark_gate escape=json
	'{"time":"$time_iso8601","method":"$request_method","path":"$uri","status":$status,"duration":$request_time}';

server {
	listen 443 ssl;
	server_name push.example.com;
	ssl_certificate     /etc/ssl/push.example.com.crt;
	ssl_certificate_key /etc/ssl/push.example.com.key;

	# Path only, no query, no headers.
	access_log /var/log/nginx/push.example.com.log bark_gate;
	# At level "error", nginx logs full request lines including the query.
	error_log /var/log/nginx/push.example.com.error.log crit;

	location /push/       { proxy_pass http://127.0.0.1:8090; proxy_read_timeout 15s; }
	location = /heartbeat { proxy_pass http://127.0.0.1:8090; }
	location = /healthz   { proxy_pass http://127.0.0.1:8090; }

	# Remove these if devices register over a private network instead.
	location = /EXAMPLEPREFIX/register { proxy_pass http://127.0.0.1:8081; }
	location /EXAMPLEPREFIX/register/  { proxy_pass http://127.0.0.1:8081; }
	location = /EXAMPLEPREFIX/ping     { proxy_pass http://127.0.0.1:8081; }

	location / { return 404; }
}
```

`proxy_pass` has no URI part, so nginx forwards the original path unchanged.
`proxy_read_timeout 15s` assumes `upstream.timeout: 10s`; keep it larger than
whatever you configure.

## Contributing an example

An example for another proxy is welcome if it meets every requirement above
and states the version and date it was tested on. Test at least: each
allowlisted path reaches the right backend unchanged; bark-server's `/push`,
`/<device_key>/...`, `/mcp` and traversal variants return 404; and with
bark-gate stopped, neither the access log nor the error log contains `k`,
`title`, `body` or `Authorization` values. Use only synthetic values.
