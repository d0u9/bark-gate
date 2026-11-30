# Reverse proxy

bark-gate does not terminate TLS. Put any reverse proxy in front of it. This
page lists what the proxy must do, then gives tested examples for Caddy and
nginx. For other proxies (Traefik, HAProxy, Cloudflare Tunnel, ...), check
each requirement against your configuration.

## Requirements

### Routing

1. **Send only bark-gate's paths to bark-gate:** `/push/`, `/heartbeat`,
   `/app/` (the [App channel](../README.md#bark-app)) and optionally
   `/healthz`. Answer everything else with 404 at the proxy.
2. **Route nothing to bark-server.** Anyone who reaches it can push through
   its `/push`, legacy `/<device_key>/...` and `/mcp` (bark-server v2.2.9 and
   later) endpoints, bypassing bark-gate. The Bark app registers through
   bark-gate's App channel instead.
3. **Keep bark-server on loopback** so it cannot be reached around the proxy.
   In Docker, keep it on an internal network and never publish its port:
   published ports bypass host firewalls.
4. **Forward paths unchanged.** Do not strip or rewrite prefixes.

### Logging

5. **Log the path, never the query.** A url-mode GET carries the token in `k`
   *and* the push content in `title` and `body`; an App channel registration
   carries the device token and key. Removing only `k` still logs the rest.
6. **Hide the App channel path.** `/app/<app_key>/...` carries the App channel
   key in the path itself, and paths such as the Bark app's test push add a
   device key after it. Log every `/app/` path as a placeholder.
7. **Do not log the proxy's own 404s.** Old links and shortcuts keep calling
   bark-server's former routes, such as `/<device_key>/...`, which put device
   keys in the path.
8. **Scrub every log the proxy writes, not only the access log.** Error logs
   often contain the full request URI:
   - Caddy's site-level `log` filters do not apply to its error log
     (`http.log.error`); add the same filter to the default logger.
   - nginx writes the full request line and upstream URL to `error_log` at
     level `error` (for example when bark-gate is down), and cannot filter it.
     Set that server's `error_log` to `crit`, and accept losing those
     diagnostics, or treat the error log as secret.
   - A CDN or WAF in front keeps its own logs too.
9. **Never log `Authorization`.** Caddy redacts it by default; do not enable
   `log_credentials`. In nginx, do not put `$http_authorization` in a log
   format.

Url tokens can still leak at the proxy layer in ways no config fully
prevents. Prefer header tokens wherever the client allows it.

### Requests

10. **Pass `Authorization` through unchanged.** Do not add proxy basic auth on
    bark-gate paths; it uses the same header.
11. **Allow request lines of at least 16 KiB and bodies of at least 16 KiB.**
    A url-mode GET push with every field at its limit has a URL of about
    11 KiB. nginx's default 8 KiB request-line buffer answers it with 414.
12. **Set the proxy's read timeout above `upstream.timeout`.** Otherwise the
    proxy answers 504 while the push still succeeds, the sender retries, and
    the phone gets the push twice.
13. **Do not cache or retry push requests.** A GET push is idempotent in HTTP
    terms, so caches and retry logic may treat it as safe. bark-gate sends
    `Cache-Control: no-store` on every response, but do not configure caching
    or upstream retries for these paths either.
14. **Restrict source addresses and rate-limit abusive clients here, if
    needed.** bark-gate ignores `X-Forwarded-For`, makes no decision by client
    IP, and does not rate-limit failed authentication, since tokens cannot be
    guessed. It logs every request, so a flood of bad requests grows its log;
    limit request rates at the proxy if that matters to you.

## Caddy

Tested 2026-12-01 with Caddy v2.11.9 (`caddy:2` image): every bark-gate path
reached bark-gate unchanged, including a url-mode push with every field at its
limit (a 10.8 KB URL); bark-server's former routes, other paths, and
`../`, `%2e%2e` and `%2f` traversal attempts returned 404 without reaching any
backend; and with bark-gate down, neither the access log nor the error log
contained a token, the App channel key, a device token, a device key or push
content.

```caddyfile
{
	# Scrubs Caddy's own logs, including http.log.error, which the site-level
	# filter below does not reach.
	log default {
		format filter {
			request>uri multi_regexp {
				regexp "(?i)^/app/.*$" "/app/<redacted>"
				regexp "\?.*$" ""
			}
		}
	}
}

push.example.com {
	log {
		output file /var/log/caddy/push.example.com.log
		format filter {
			request>uri multi_regexp {
				regexp "(?i)^/app/.*$" "/app/<redacted>"
				regexp "\?.*$" ""
			}
		}
	}

	@gate path /push/* /heartbeat /healthz /app/*
	handle @gate {
		reverse_proxy 127.0.0.1:8090
	}

	handle {
		log_skip
		respond 404
	}
}
```

Caddy's path matcher is case-insensitive, so `/APP/...` and `/PUSH/...` also
reach bark-gate, which answers them with 404. The `(?i)` in the filter hides
such paths too.

Caddy matches routes on the decoded path but filters the raw URI, so a
percent-encoded path such as `/%61pp/<app_key>/ping` reaches bark-gate and is
logged with the key. Only someone who already has the key can send it, and the
Bark app never encodes the path; treat it as a known limitation.

## nginx

Tested 2026-12-01 with nginx 1.31.10 (`nginx:mainline` image), with the same
checks and results as Caddy. Without `large_client_header_buffers`, the long
push got 414. The TLS lines are standard nginx configuration
and were not part of the test.

```nginx
# In the http block.
map $uri $bark_gate_path {
	~*^/app/ /app/<redacted>;
	default  $uri;
}
log_format bark_gate escape=json
	'{"time":"$time_iso8601","method":"$request_method","path":"$bark_gate_path","status":$status,"duration":$request_time}';

server {
	listen 443 ssl;
	server_name push.example.com;
	ssl_certificate     /etc/ssl/push.example.com.crt;
	ssl_certificate_key /etc/ssl/push.example.com.key;

	# The longest url-mode push has a URL of about 11 KiB; the default is 8k.
	large_client_header_buffers 4 16k;

	# Path only, no query, no headers, App channel key hidden.
	access_log /var/log/nginx/push.example.com.log bark_gate;
	# At level "error", nginx logs full request lines including the query.
	error_log /var/log/nginx/push.example.com.error.log crit;

	location /push/       { proxy_pass http://127.0.0.1:8090; proxy_read_timeout 15s; }
	location = /heartbeat { proxy_pass http://127.0.0.1:8090; }
	location = /healthz   { proxy_pass http://127.0.0.1:8090; }
	location /app/        { proxy_pass http://127.0.0.1:8090; }

	location / { access_log off; return 404; }
}
```

`proxy_pass` has no URI part, so nginx forwards the original path unchanged.
`proxy_read_timeout 15s` assumes `upstream.timeout: 10s`; keep it larger than
whatever you configure.

## Contributing an example

An example for another proxy is welcome if it meets every requirement above
and states the version and date it was tested on. Test at least:

- each bark-gate path, including `/app/<app_key>/ping`,
  `/app/<app_key>/register?...` and a url-mode push of about 11 KiB, reaches
  bark-gate unchanged;
- bark-server's routes (`/<prefix>/push`, `/<prefix>/register`, `/push`,
  `/register`, `/<device_key>/...`, `/mcp`) and traversal variants return 404
  without reaching any backend;
- with bark-gate stopped, neither the access log nor the error log contains
  `k`, `title`, `body`, `Authorization`, the App channel key, `devicetoken` or
  a device key, including for `/app/<app_key>/<device_key>/...` and
  `/<device_key>/...`.

Use only synthetic values.
