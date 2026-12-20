package version

// UpstreamVersion is the official Nginx UI release this Lite build is based
// on. Version above is the Lite version: what the product reports everywhere
// the operator looks. Plugins are written against official releases, so every
// answer the plugin system gives about the host uses this value instead: the
// min_nginx_ui_version gate, the catalog releases it offers, the
// NGINX_UI_VERSION environment variable and the version in the plugin
// handshake.
//
// Bump it when a newer upstream release is merged, and never above the
// release whose plugin API this build really implements.
const UpstreamVersion = "3.0.9"
