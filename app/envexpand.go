package app

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// envReference matches an escaped "$$" or a "${NAME}" reference.
var envReference = regexp.MustCompile(`\$\$|\$\{([^}]*)\}`)

// sectionsWithOwnTemplates hold workflow templates, which use the same
// ${...} syntax for values only known while a workflow runs - they are left
// for the workflow engine to resolve.
var sectionsWithOwnTemplates = map[string]bool{"workflows": true, "jobs": true}

// expandEnv replaces every ${NAME} in the scalar values below node with the
// environment variable NAME, and "$$" with a literal "$". A reference to an
// unset variable is an error naming the variable and the key it is in.
func expandEnv(node *yaml.Node) error {
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	if node.Kind != yaml.MappingNode {
		return expandEnvBelow(node, "")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		section := node.Content[i].Value
		if sectionsWithOwnTemplates[section] {
			continue
		}
		if err := expandEnvBelow(node.Content[i+1], section); err != nil {
			return err
		}
	}
	return nil
}

func expandEnvBelow(node *yaml.Node, key string) error {
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			if err := expandEnvBelow(node.Content[i+1], joinKey(key, node.Content[i].Value)); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, item := range node.Content {
			if err := expandEnvBelow(item, fmt.Sprintf("%s[%d]", key, i)); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		expanded, err := expandEnvString(node.Value)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if expanded != node.Value {
			node.Value = expanded
			// Let the expanded value be typed afresh, so ${PORT} can fill
			// a number just as a literal would - but never as null: a
			// password "null" from the environment is still that string.
			node.Tag = ""
			if node.ShortTag() == "!!null" {
				node.Tag = "!!str"
			}
		}
	}
	return nil
}

func expandEnvString(value string) (string, error) {
	var unset []string
	expanded := envReference.ReplaceAllStringFunc(value, func(ref string) string {
		if ref == "$$" {
			return "$"
		}
		name := strings.TrimSuffix(strings.TrimPrefix(ref, "${"), "}")
		v, ok := os.LookupEnv(name)
		if !ok {
			unset = append(unset, name)
		}
		return v
	})
	if len(unset) > 0 {
		return "", fmt.Errorf("environment variable %q is not set", unset[0])
	}
	return expanded, nil
}

func joinKey(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}
