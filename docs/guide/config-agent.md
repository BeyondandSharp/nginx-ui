# Agent Configuration

The agent reads `agent.ini` (or `--config PATH`) and then applies
`NGINX_UI_AGENT_<SECTION>_<KEY>` environment overrides. A missing file is
allowed so a container can be configured entirely through environment
variables.

## [server]

| Key | Type | Default | Description |
| --- | --- | --- | --- |
| `host` | string | `0.0.0.0` | Listen address. |
| `port` | int | `9001` | Listen port. |
| `run_mode` | string | `release` | `debug` enables debug logging. |

## [tls]

| Key | Type | Description |
| --- | --- | --- |
| `cert_file` | string | PEM certificate chain. |
| `key_file` | string | PEM private key. Both fields must be set together. |

Without TLS the agent refuses a non-loopback listener unless
`[agent] allow_insecure` is `true`.

## [nginx]

| Key | Description |
| --- | --- |
| `sbin_path` | nginx executable. Discovered from `PATH` when empty. |
| `config_dir` | Configuration directory. Derived from `nginx -V`. |
| `config_path` | Main `nginx.conf`. |
| `pid_path` | Master PID file. |
| `access_log_path` | Access log. |
| `error_log_path` | Error log. |
| `sites_available_dir`, `sites_enabled_dir` | Site layout; derived from `config_dir`. |
| `streams_available_dir`, `streams_enabled_dir` | Stream layout; derived from `config_dir`. |
| `maintenance_dir` | Maintenance configuration directory. |
| `log_dirs` | Comma/newline separated extra log directories the agent may read. |
| `cert_dirs` | Comma/newline separated certificate directories the agent may write. |
| `command_timeout` | Bounds every nginx invocation. Default `30s`. |
| `restart_strategy` | `auto`, `start-stop-daemon`, or `signal`. |

All paths must be absolute when set. The allowlist is the union of the
configuration, site, stream, certificate, log, and maintenance directories.

## [node]

| Key | Description |
| --- | --- |
| `name` | Display name (informational). |
| `bootstrap_secret` | Secret used only for the initial pairing. Required to pair. |
| `data_dir` | Agent state (instance id, credentials, journal). Default `/var/lib/nginx-ui-agent`. |
| `instance_id` | Optional fixed UUID. Generated and persisted when empty. |

## [agent]

| Key | Default | Description |
| --- | --- | --- |
| `allow_insecure` | `false` | Allow plaintext on a non-loopback listener. |
| `max_body_bytes` | `16777216` | Maximum signed request body (1 MiB–128 MiB). |
| `modules` | `false` | Enable the signed module host. The managed node profile requires it (`true`) because features are composed from modules; modules execute with the agent's privileges, so keep it enabled only on trusted hosts. |

## Environment overrides

Every key has an environment form, for example:

```bash
NGINX_UI_AGENT_SERVER_PORT=9443
NGINX_UI_AGENT_TLS_CERT_FILE=/etc/nginx-ui-agent/tls.crt
NGINX_UI_AGENT_TLS_KEY_FILE=/etc/nginx-ui-agent/tls.key
NGINX_UI_AGENT_NODE_BOOTSTRAP_SECRET=...
NGINX_UI_AGENT_NGINX_CONFIG_DIR=/etc/nginx
NGINX_UI_AGENT_NGINX_CERT_DIRS=/etc/nginx/ssl,/etc/letsencrypt/live
NGINX_UI_AGENT_NGINX_LOG_DIRS=/var/log/nginx
NGINX_UI_AGENT_ALLOW_INSECURE=true
NGINX_UI_AGENT_MAX_BODY_BYTES=16777216
```
