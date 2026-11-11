// Package siteurl parses the URLs published by one nginx site configuration.
//
// It carries no cache and no database dependency: callers supply the
// configuration file path, the nginx configuration root used to bound include
// resolution, and the stat/read functions used to load include files. The
// controller passes its target filesystem helpers, while the node module passes
// the local filesystem of the node it runs on.
package siteurl

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/uozi-tech/cosy/logger"
)

// Options configures one parse of a site configuration.
type Options struct {
	// ConfigPath locates the configuration file. A relative include is
	// resolved against its directory first and then against ConfRoot.
	ConfigPath string
	// ConfRoot bounds include resolution. An empty value uses the
	// configuration file directory as the root.
	ConfRoot string
	// Stat and ReadFile resolve one include directive. When either is nil,
	// includes are skipped and only the listen directives of the server block
	// itself are used.
	Stat     func(string) (os.FileInfo, error)
	ReadFile func(string) ([]byte, error)
}

// ParseSiteURLs returns the URLs published by one site configuration file. It
// applies the site index's server_name/listen/return rules - including listen
// directives a server block pulls in through an include file - and never reads
// or writes the site index cache.
//
// The include reader is bounded by Options.ConfRoot: a relative include is
// resolved against the configuration file directory first and then against the
// root, and an include outside the root is ignored. A wildcard include is
// skipped because it may expand to several files.
func ParseSiteURLs(content []byte, options Options) ([]string, error) {
	// Regular expressions for server_name and listen directives
	serverNameRegex := regexp.MustCompile(`(?m)^[ \t]*server_name\s+([^;#]+);`)
	listenRegex := regexp.MustCompile(`(?m)^[ \t]*listen\s+([^;#]+);`)
	includeRegex := regexp.MustCompile(`(?m)^[ \t]*include\s+([^;#]+);`)
	returnRegex := regexp.MustCompile(`(?m)^[ \t]*return\s+30[1-8]\s+https://[^\s;#]+`)

	baseDir := filepath.Dir(options.ConfigPath)
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		logger.Debugf("Failed to resolve base path for config %s: %v", options.ConfigPath, err)
		return nil, err
	}

	allowedRoot := baseAbs
	if confRoot := strings.TrimSpace(options.ConfRoot); confRoot != "" {
		confRootAbs, err := filepath.Abs(confRoot)
		if err != nil {
			logger.Debugf("Failed to resolve nginx conf root %s: %v", confRoot, err)
		} else {
			allowedRoot = confRootAbs
		}
	}

	// Find server blocks
	serverBlockRegex := regexp.MustCompile(`(?ms)server\s*\{[^\{]*((.*?\{.*?\})*?[^\}]*)\}`)
	serverBlocks := serverBlockRegex.FindAllSubmatch(content, -1)

	urls := make([]string, 0)

	// Map to track hosts, their SSL status and port
	type hostInfo struct {
		hasSSL      bool
		port        int
		priority    int  // Higher priority for public ports
		hasRedirect bool // Whether this server block has HTTPS redirect
	}
	hostMap := make(map[string]hostInfo)

	for _, block := range serverBlocks {
		serverBlockContent := block[0]

		// Extract server_name values
		serverNameMatches := serverNameRegex.FindSubmatch(serverBlockContent)
		if len(serverNameMatches) < 2 {
			continue
		}

		// Get all server names
		serverNames := strings.Fields(string(serverNameMatches[1]))
		var validServerNames []string

		// Filter valid domain names and IPs
		for _, name := range serverNames {
			// Skip placeholder names
			if name == "_" || name == "localhost" {
				continue
			}

			// Check if it's a valid IP
			if net.ParseIP(name) != nil {
				validServerNames = append(validServerNames, name)
				continue
			}

			// Basic domain validation
			if isValidDomain(name) {
				validServerNames = append(validServerNames, name)
			}
		}

		if len(validServerNames) == 0 {
			continue
		}

		// Check if this server block has HTTPS redirect
		hasRedirect := returnRegex.Match(serverBlockContent)

		// Collect listen directives from this server block and its includes
		listenMatches := listenRegex.FindAllSubmatch(serverBlockContent, -1)

		// Parse includes inside the server block (common pattern: listen is placed in snippet)
		includeMatches := includeRegex.FindAllSubmatch(serverBlockContent, -1)
		for _, match := range includeMatches {
			if len(match) < 2 {
				continue
			}
			includePath := strings.TrimSpace(string(match[1]))
			includePath = strings.Trim(includePath, `"'`)
			// Skip wildcard includes for now; they can represent multiple files
			if strings.Contains(includePath, "*") {
				logger.Debugf("Skipping wildcard include in site scan: %s", includePath)
				continue
			}
			if options.Stat == nil || options.ReadFile == nil {
				continue
			}

			// Resolve relative paths: prefer same directory; fallback to nginx root (allowedRoot)
			if !filepath.IsAbs(includePath) {
				candidate := filepath.Join(baseDir, includePath)
				if _, err := options.Stat(candidate); err != nil {
					altCandidate := filepath.Join(allowedRoot, includePath)
					if _, altErr := options.Stat(altCandidate); altErr == nil {
						candidate = altCandidate
					}
				}
				includePath = candidate
			}

			includePath = filepath.Clean(includePath)
			includeAbs, err := filepath.Abs(includePath)
			if err != nil {
				logger.Debugf("Failed to resolve absolute path for include during site scan: %s, error: %v", includePath, err)
				continue
			}

			rel, err := filepath.Rel(allowedRoot, includeAbs)
			if err != nil || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
				logger.Debugf("Blocked include outside base config directory during site scan: %s", includeAbs)
				continue
			}

			includeContent, err := options.ReadFile(includeAbs)
			if err != nil {
				logger.Debugf("Failed to read include file during site scan: %s, error: %v", includeAbs, err)
				continue
			}

			includeListens := listenRegex.FindAllSubmatch(includeContent, -1)
			if len(includeListens) == 0 {
				logger.Debugf("No listen directives found in include file during site scan: %s", includePath)
				continue
			}
			listenMatches = append(listenMatches, includeListens...)
		}

		// If no listen directives were found, assume default HTTP :80 to keep site visible
		if len(listenMatches) == 0 {
			logger.Debugf("No listen directive found for server block in %s, defaulting to :80 http", options.ConfigPath)
			listenMatches = append(listenMatches, [][]byte{{}, []byte("80")})
		}

		for _, match := range listenMatches {
			if len(match) >= 2 {
				listenValue := strings.TrimSpace(string(match[1]))
				hasSSL := strings.Contains(listenValue, "ssl")
				port := 80 // Default HTTP port
				priority := 1

				if hasSSL {
					port = 443   // Default HTTPS port
					priority = 3 // SSL has highest priority
				} else if hasRedirect {
					priority = 2 // HTTP with redirect has medium priority
				}

				// Parse different listen directive formats
				// Format examples:
				// - 80
				// - 443 ssl
				// - [::]:80
				// - 127.0.0.1:8443 ssl
				// - *:80

				// Remove extra parameters (ssl, http2, etc.) for parsing
				listenParts := strings.Fields(listenValue)
				if len(listenParts) > 0 {
					addressPart := listenParts[0]

					// Extract port from various formats
					var extractedPort int
					var err error

					if strings.Contains(addressPart, ":") {
						// Handle IPv6 format [::]:port or IPv4 format ip:port
						if strings.HasPrefix(addressPart, "[") {
							// IPv6 format: [::]:80
							if colonIndex := strings.LastIndex(addressPart, ":"); colonIndex != -1 {
								portStr := addressPart[colonIndex+1:]
								extractedPort, err = strconv.Atoi(portStr)
							}
						} else {
							// IPv4 format: 127.0.0.1:8443 or *:80
							if colonIndex := strings.LastIndex(addressPart, ":"); colonIndex != -1 {
								portStr := addressPart[colonIndex+1:]
								extractedPort, err = strconv.Atoi(portStr)
							}
						}
					} else {
						// Just a port number: 80, 443
						extractedPort, err = strconv.Atoi(addressPart)
					}

					if err == nil && extractedPort > 0 {
						port = extractedPort
					}
				}

				// Update host map with SSL status and port, prioritizing public ports
				for _, name := range validServerNames {
					info, exists := hostMap[name]

					// Update if:
					// 1. Host doesn't exist yet
					// 2. New entry has higher priority (SSL > redirect > plain HTTP, public > private)
					// 3. Same priority but adding SSL
					if !exists ||
						priority > info.priority ||
						(priority == info.priority && hasSSL && !info.hasSSL) {
						hostMap[name] = hostInfo{
							hasSSL:      hasSSL,
							port:        port,
							priority:    priority,
							hasRedirect: hasRedirect,
						}
					}
				}
			}
		}
	}

	// Generate URLs from the host map
	for host, info := range hostMap {
		protocol := "http"
		defaultPort := 80

		// If we have a redirect to HTTPS, prefer HTTPS URL
		if info.hasSSL || info.hasRedirect {
			protocol = "https"
			defaultPort = 443
		}

		url := protocol + "://" + host

		// Add port to URL if non-standard
		if info.port != defaultPort && info.hasSSL {
			// Only add port for SSL if it's not the default SSL port
			url += ":" + strconv.Itoa(info.port)
		} else if info.port != defaultPort && !info.hasSSL && !info.hasRedirect {
			// Add port for non-SSL, non-redirect cases
			url += ":" + strconv.Itoa(info.port)
		}

		urls = append(urls, url)
	}

	return urls, nil
}

// isValidDomain performs a basic validation of domain names
func isValidDomain(domain string) bool {
	// Basic validation: contains at least one dot and no spaces
	return strings.Contains(domain, ".") && !strings.Contains(domain, " ")
}
