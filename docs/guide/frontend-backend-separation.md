# Frontend and backend separation

The frontend can be deployed independently from the controller API.

## Build

```bash
cd app
bun install
bun run build
```

Deploy `app/dist` to any static host.

## Runtime API configuration

Edit `dist/config.js` after a build, without rebuilding:

```js
window.__NGINX_UI_CONFIG__ = {
  apiBase: 'https://api.example.com/api',
  wsBase: 'wss://api.example.com/',
}
```

If `wsBase` is omitted, the frontend derives the WebSocket origin from
`apiBase`.

## Backend CORS and cookies

Set the allowed frontend origins:

```bash
NGINX_UI_CORS_ORIGINS=https://ui.example.com
```

For separate API and UI domains over HTTPS, enable cross-site cookies:

```bash
NGINX_UI_CROSS_ORIGIN=true
```

Cross-site cookies require HTTPS; the session cookie is then issued with
`SameSite=None; Secure`.

## WebSocket origins

Configure the controller's trusted WebSocket origins to include the frontend
origin:

```ini
[http]
websocket_trusted_origins = https://ui.example.com
```

## Same-origin reverse proxy

Separating the build and deployment does not require separate domains. The
simplest deployment is still same-origin reverse proxying:

```nginx
location / {
    root /srv/nginx-ui;
    try_files $uri $uri/ /index.html;
}

location /api/ {
    proxy_pass http://127.0.0.1:9000;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
}
```
