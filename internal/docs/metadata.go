package docs

import (
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// Metadata is optional. Invalid or unterminated frontmatter remains ordinary text.
type documentMetadata struct {
	ID      string   `yaml:"id"`
	Title   string   `yaml:"title"`
	Aliases []string `yaml:"aliases"`
	Tags    []string `yaml:"tags"`
}

func markdownMetadata(content string) (documentMetadata, int) {
	var meta documentMetadata
	opening := 0
	switch {
	case strings.HasPrefix(content, "---\n"):
		opening = 4
	case strings.HasPrefix(content, "---\r\n"):
		opening = 5
	default:
		return meta, 0
	}
	offset := opening
	for _, line := range strings.SplitAfter(content[opening:], "\n") {
		if strings.TrimSpace(line) == "---" {
			if err := yaml.Unmarshal([]byte(content[opening:offset]), &meta); err != nil {
				return documentMetadata{}, 0
			}
			return meta, offset + len(line)
		}
		offset += len(line)
	}
	return meta, 0
}

func documentTitle(p string, chunks []Chunk) string {
	for _, c := range chunks {
		if c.metadata.Title != "" {
			return c.metadata.Title
		}
		if c.Heading != "" {
			return strings.SplitN(c.Heading, " / ", 2)[0]
		}
	}
	return strings.TrimSuffix(path.Base(p), path.Ext(p))
}
