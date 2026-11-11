import { LocaleSpecificConfig, DefaultTheme } from 'vitepress'
import { demoUrl } from './common'

export const enConfig: LocaleSpecificConfig<DefaultTheme.Config> = {
  themeConfig: {
    nav: [
      { text: 'Home', link: '/' },
      { text: 'Guide', link: '/guide/about' },
      { text: 'Sponsor', link: '/sponsor' },
      { text: 'Demo', link: demoUrl }
    ],

    sidebar: {
      '/guide/': [
        {
          text: 'Introduction',
          collapsed: false,
          items: [
            { text: 'What is Nginx UI?', link: '/guide/about' },
            { text: 'Getting Started', link: '/guide/getting-started' },
            { text: 'Install with Homebrew', link: '/guide/install-homebrew' },
            { text: 'Install with Winget', link: '/guide/install-winget' },
            { text: 'Install Script', link: '/guide/install-script-linux' },
            { text: 'Install on Kubernetes', link: '/guide/install-kubernetes' },
            { text: 'Install on OpenWrt', link: '/guide/install-openwrt' },
            { text: 'Install on Unraid', link: '/guide/install-unraid' }
          ]
        },
        {
          text: 'Deployment',
          collapsed: false,
          items: [
            { text: 'Manage Host Nginx from Docker', link: '/guide/manage-host-nginx-from-docker' },
            { text: 'Manage Multi-Host Nginx with Cluster', link: '/guide/manage-multi-host-nginx-with-cluster' },
            { text: 'Headless Core Node', link: '/guide/agent-node' }
          ]
        },
        {
          text: 'Development',
          collapsed: false,
          items: [
            { text: 'Devcontainer', link: '/guide/devcontainer' },
            { text: 'Build', link: '/guide/build' },
            { text: 'Core Architecture', link: '/guide/core-architecture' },
            { text: 'Module Development', link: '/guide/module-development' },
            { text: 'Module Structure', link: '/guide/module-structure' },
            { text: 'Module Storage Contract', link: '/guide/module-storage-contract' },
            { text: 'Node DB Migration Plan', link: '/guide/node-db-migration-plan' },
            { text: 'Node DB Ownership', link: '/guide/node-db-ownership' },
            { text: 'Node DB Schema Snapshot', link: '/guide/node-db-schema-snapshot' },
            { text: 'Node DB Rollback', link: '/guide/node-db-rollback' },
            { text: 'Node DB Operations', link: '/guide/node-db-operations' },
            { text: 'Cert Store Node Migration', link: '/guide/cert-store-node-migration' },
            { text: 'Remaining Reader Migration', link: '/guide/node-db-reader-migration' },
            { text: 'Core Migration Notes', link: '/guide/core-migration' },
            { text: 'Certificate Renewal on Nodes', link: '/guide/certificate-node-renewal' },
            { text: 'Project Structure', link: '/guide/project-structure' },
            { text: 'Config Template', link: '/guide/nginx-ui-template' },
            { text: 'Snippets', link: '/guide/snippets' },
            { text: 'Translation', link: '/guide/dev-translate' },
            { text: 'Contributing', link: '/guide/contributing' }
          ]
        },
        {
          text: 'MCP',
          collapsed: false,
          items: [
            { text: 'Overview', link: '/guide/mcp' },
            { text: 'Configuration Management', link: '/guide/mcp-config' },
            { text: 'Nginx Service Management', link: '/guide/mcp-nginx' },
          ]
        },
        {
          text: 'Automation',
          collapsed: false,
          items: [
            { text: 'Command Line Interface', link: '/guide/cli' },
            { text: 'MFA Policy and Recovery', link: '/guide/mfa' },
            { text: 'Ingress API', link: '/guide/ingress' },
          ]
        },
        {
          text: 'Configuration',
          collapsed: false,
          items: [
            { text: 'App', link: '/guide/config-app' },
            { text: 'Auth', link: '/guide/config-auth' },
            { text: 'Backup', link: '/guide/config-backup' },
            { text: 'Casdoor', link: '/guide/config-casdoor' },
            { text: 'Cert', link: '/guide/config-cert' },
            { text: 'Cluster', link: '/guide/config-cluster' },
            { text: 'Crypto', link: '/guide/config-crypto' },
            { text: 'Database', link: '/guide/config-database' },
            { text: 'Http', link: '/guide/config-http' },
            { text: 'Logrotate', link: '/guide/config-logrotate' },
            { text: 'Nginx', link: '/guide/config-nginx' },
            { text: 'Nginx Log', link: '/guide/config-nginx-log' },
            { text: 'Node', link: '/guide/config-node' },
            { text: 'Agent', link: '/guide/config-agent' },
            { text: 'Open ID Connect (OIDC)', link: '/guide/config-oidc' },
            { text: 'Open AI', link: '/guide/config-openai' },
            { text: 'Server', link: '/guide/config-server' },
            { text: 'Site Check', link: '/guide/config-sitecheck' },
            { text: 'Terminal', link: '/guide/config-terminal' },
            { text: 'Webauthn', link: '/guide/config-webauthn' }
          ]
        },
        {
          text: 'Environment Variables',
          collapsed: false,
          items: [
            { text: 'Reference', link: '/guide/env' },
          ]
        },
        {
          text: 'Appendix',
          collapsed: false,
          items: [
            { text: 'Docker WebSocket Fix', link: '/guide/docker-websocket-fix' },
            { text: 'Nginx Proxy Example', link: '/guide/nginx-proxy-example' },
            { text: 'Reset Password', link: '/guide/reset-password' },
            { text: 'License', link: '/guide/license' }
          ]
        }
      ]
    }
  }
}
