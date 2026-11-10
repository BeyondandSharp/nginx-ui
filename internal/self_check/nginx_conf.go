package self_check

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/tufanbarisyildirim/gonginx/config"
	"github.com/tufanbarisyildirim/gonginx/dumper"
	"github.com/tufanbarisyildirim/gonginx/parser"
)

// nginxConfInclude describes an include line an Nginx configuration block is
// expected to carry.
type nginxConfInclude struct {
	block      string
	pattern    string
	noBlockErr error
	missingErr error
}

var (
	sitesEnabledInclude = nginxConfInclude{
		block:      "http",
		pattern:    "sites-enabled/*",
		noBlockErr: ErrNginxConfNoHttpBlock,
		missingErr: ErrNginxConfNotIncludeSitesEnabled,
	}
	streamsEnabledInclude = nginxConfInclude{
		block:      "stream",
		pattern:    "streams-enabled/*",
		noBlockErr: ErrNginxConfNoStreamBlock,
		missingErr: ErrNginxConfNotIncludeStreamEnabled,
	}
	confDInclude = nginxConfInclude{
		block:      "http",
		pattern:    "conf.d/*",
		noBlockErr: ErrNginxConfNoHttpBlock,
		missingErr: ErrNginxConfNotIncludeConfD,
	}
)

func parseNginxConf(content []byte) (*config.Config, error) {
	p := parser.NewStringParser(string(content), parser.WithSkipValidDirectivesErr())
	c, err := p.Parse()
	if err != nil {
		return nil, ErrParseNginxConf
	}
	return c, nil
}

// isIncludeOf reports whether directive is an include of pattern.
func isIncludeOf(directive config.IDirective, pattern string) bool {
	return directive.GetName() == "include" &&
		len(directive.GetParameters()) > 0 &&
		strings.Contains(directive.GetParameters()[0].Value, pattern)
}

// appendDirective adds directive to a parsed http or generic block.
func appendDirective(block config.IBlock, directive config.IDirective) {
	switch b := block.(type) {
	case *config.HTTP:
		b.Directives = append(b.Directives, directive)
	case *config.Block:
		b.Directives = append(b.Directives, directive)
	}
}

func (inc nginxConfInclude) check() error {
	content, err := os.ReadFile(nginx.GetConfEntryPath())
	if err != nil {
		return ErrFailedToReadNginxConf
	}

	c, err := parseNginxConf(content)
	if err != nil {
		return err
	}

	for _, v := range c.Block.Directives {
		if v.GetName() != inc.block {
			continue
		}
		for _, directive := range v.GetBlock().GetDirectives() {
			if isIncludeOf(directive, inc.pattern) {
				return nil
			}
		}
		return inc.missingErr
	}

	return inc.noBlockErr
}

func (inc nginxConfInclude) fix() error {
	path := nginx.GetConfEntryPath()

	content, err := os.ReadFile(path)
	if err != nil {
		return ErrFailedToReadNginxConf
	}

	c, err := parseNginxConf(content)
	if err != nil {
		return err
	}

	backup := func() error {
		backupPath := fmt.Sprintf("%s.bak.%d", path, time.Now().Unix())
		if err := os.WriteFile(backupPath, content, 0644); err != nil {
			return ErrFailedToCreateBackup
		}
		return nil
	}

	for _, v := range c.Block.Directives {
		if v.GetName() != inc.block {
			continue
		}

		for _, directive := range v.GetBlock().GetDirectives() {
			if isIncludeOf(directive, inc.pattern) {
				return nil
			}
		}

		if err := backup(); err != nil {
			return err
		}

		appendDirective(v.GetBlock(), &config.Directive{
			Name:       "include",
			Parameters: []config.Parameter{{Value: resolvePath(inc.pattern)}},
		})
		return os.WriteFile(path, []byte(dumper.DumpBlock(c.Block, dumper.IndentedStyle)), 0644)
	}

	if err := backup(); err != nil {
		return err
	}

	content = append(content, fmt.Appendf(nil, "\n%s {\n\tinclude %s;\n}\n", inc.block, resolvePath(inc.pattern))...)
	return os.WriteFile(path, content, 0644)
}

// CheckNginxConfIncludeSites checks if nginx.conf include sites-enabled
func CheckNginxConfIncludeSites() error {
	return sitesEnabledInclude.check()
}

// CheckNginxConfIncludeStreams checks if nginx.conf include streams-enabled
func CheckNginxConfIncludeStreams() error {
	return streamsEnabledInclude.check()
}

// FixNginxConfIncludeSites attempts to fix nginx.conf include sites-enabled
func FixNginxConfIncludeSites() error {
	return sitesEnabledInclude.fix()
}

// FixNginxConfIncludeStreams attempts to fix nginx.conf include streams-enabled
func FixNginxConfIncludeStreams() error {
	return streamsEnabledInclude.fix()
}

// CheckNginxConfIncludeConfD checks if nginx.conf includes conf.d directory
func CheckNginxConfIncludeConfD() error {
	return confDInclude.check()
}

// FixNginxConfIncludeConfD attempts to fix nginx.conf to include conf.d directory
func FixNginxConfIncludeConfD() error {
	return confDInclude.fix()
}
