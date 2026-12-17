package smartrouting

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// PolicyPath and the built-in category IDs define the project policy layout.
const (
	PolicyPath        = ".ao/routing.yaml"
	General           = "general"
	Fast              = "fast"
	maxPolicyBytes    = 64 << 10
	SelectionBalanced = "balanced"
	SelectionOrdered  = "ordered"
)

var categoryID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Choice is an approved model and its optional native effort IDs.
type Choice struct {
	Harness      domain.AgentHarness `yaml:"harness" json:"harness"`
	Model        string              `yaml:"model" json:"model"`
	Effort       string              `yaml:"effort,omitempty" json:"effort,omitempty"`
	HigherEffort string              `yaml:"higherEffort,omitempty" json:"higherEffort,omitempty"`
}

// Category pairs selection guidance with an ordered list of choices.
type Category struct {
	ID          string   `yaml:"id"`
	Description string   `yaml:"description,omitempty"`
	Selection   string   `yaml:"selection,omitempty"`
	Choices     []Choice `yaml:"choices,omitempty"`
}

func (c Category) selectionMode() string {
	if c.Selection == "" {
		return SelectionBalanced
	}
	return c.Selection
}

// Policy contains the validated categories for one project.
type Policy struct {
	categories []Category
}

type document struct {
	Version    int        `yaml:"version"`
	Categories []Category `yaml:"categories"`
}

// Load reads the project policy, treating a missing file as the built-ins only.
func Load(ctx context.Context, projectRoot string) (Policy, error) {
	if err := ctx.Err(); err != nil {
		return Policy{}, err
	}
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return Policy{}, errors.Errorf("open project root: %w", err)
	}
	defer func() { _ = root.Close() }()
	data, err := readPolicy(ctx, root)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Policy{}, ctxErr
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Policy{}, nil
		}
		return Policy{}, errors.Errorf("%s: %w", PolicyPath, err)
	}
	policy, err := parse(data)
	if err != nil {
		return Policy{}, errors.Errorf("%s: %w", PolicyPath, err)
	}
	return policy, nil
}

func readPolicy(ctx context.Context, root *os.Root) ([]byte, error) {
	dir, err := root.Lstat(".ao")
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() {
		return nil, errors.New(".ao must be a directory, not a symlink")
	}
	info, err := root.Lstat(PolicyPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("policy must be a regular file, not a symlink")
	}
	if info.Size() > maxPolicyBytes {
		return nil, errors.Errorf("policy exceeds %d bytes", maxPolicyBytes)
	}
	f, err := root.OpenFile(PolicyPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("policy changed while opening it")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPolicyBytes {
		return nil, errors.Errorf("policy exceeds %d bytes", maxPolicyBytes)
	}
	return data, nil
}

func parse(data []byte) (Policy, error) {
	if !utf8.Valid(data) {
		return Policy{}, errors.New("policy must be UTF-8")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var node yaml.Node
	if err := dec.Decode(&node); err != nil {
		if errors.Is(err, io.EOF) {
			return Policy{}, errors.New("policy is empty; specify version: 1 or remove the file")
		}
		return Policy{}, errors.Errorf("read YAML: %w", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return Policy{}, errors.New("policy must contain exactly one YAML document")
	}
	if hasYAMLReferences(&node) {
		return Policy{}, errors.New("YAML anchors, aliases, and merge keys are not supported")
	}
	if len(node.Content) == 1 && node.Content[0].Tag == "!!null" && node.Content[0].Value == "" {
		return Policy{}, errors.New("policy is empty; specify version: 1 or remove the file")
	}
	var doc document
	dec = yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return Policy{}, errors.Errorf("decode policy: %w", err)
	}
	if doc.Version != 1 {
		return Policy{}, errors.New("policy version must be 1")
	}
	seen := make(map[string]bool, len(doc.Categories))
	for _, c := range doc.Categories {
		if err := validateCategory(c); err != nil {
			return Policy{}, err
		}
		if seen[c.ID] {
			return Policy{}, errors.Errorf("duplicate category %q", c.ID)
		}
		seen[c.ID] = true
	}
	return Policy{categories: doc.Categories}, nil
}

func hasYAMLReferences(n *yaml.Node) bool {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Tag == "!!merge" {
		return true
	}
	return slices.ContainsFunc(n.Content, hasYAMLReferences)
}

func validateCategory(c Category) error {
	if len(c.ID) > 63 || !categoryID.MatchString(c.ID) {
		return errors.Errorf("invalid category ID %q: use lowercase letters, digits, and hyphens (1–63 characters)", c.ID)
	}
	switch c.Selection {
	case "", SelectionBalanced, SelectionOrdered:
	default:
		return errors.Errorf("category %q: selection must be balanced or ordered", c.ID)
	}
	if c.ID != Fast && c.ID != General && (strings.TrimSpace(c.Description) == "" || len(c.Choices) == 0) {
		return errors.Errorf("category %q requires a description and at least one choice", c.ID)
	}
	type choiceKey struct {
		harness domain.AgentHarness
		model   string
	}
	seen := make(map[choiceKey]bool, len(c.Choices))
	for i, choice := range c.Choices {
		if !choice.Harness.IsKnown() {
			return errors.Errorf("category %q choice %d: unknown harness %q", c.ID, i+1, choice.Harness)
		}
		if !validIdentifier(choice.Model) {
			return errors.Errorf("category %q choice %d: model must be a nonempty model ID", c.ID, i+1)
		}
		if choice.Effort != "" && !validIdentifier(choice.Effort) || choice.HigherEffort != "" && !validIdentifier(choice.HigherEffort) {
			return errors.Errorf("category %q choice %d: effort must be an effort ID", c.ID, i+1)
		}
		if choice.HigherEffort != "" && choice.Effort == "" {
			return errors.Errorf("category %q choice %d: higherEffort requires effort", c.ID, i+1)
		}
		key := choiceKey{choice.Harness, choice.Model}
		if seen[key] {
			return errors.Errorf("category %q has a duplicate choice for %s / %s", c.ID, choice.Harness, choice.Model)
		}
		seen[key] = true
	}
	return nil
}

func validIdentifier(id string) bool {
	return id != "" && !strings.HasPrefix(id, "-") && strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) == -1
}

// Categories returns the two built-ins followed by the project categories.
func (p Policy) Categories() []Category {
	general, _ := p.category(General)
	fast, _ := p.category(Fast)
	out := []Category{fast, general}
	for _, c := range p.categories {
		if c.ID != Fast && c.ID != General {
			c.Choices = slices.Clone(c.Choices)
			out = append(out, c)
		}
	}
	return out
}

func (p Policy) category(id string) (Category, bool) {
	description := ""
	switch id {
	case Fast:
		description = "Bounded, low-risk work with an obvious check."
	case General:
		description = "The default for work without a clear specialist category."
	}
	for _, c := range p.categories {
		if c.ID == id {
			if c.Description == "" {
				c.Description = description
			}
			c.Choices = slices.Clone(c.Choices)
			return c, true
		}
	}
	if description != "" {
		return Category{ID: id, Description: description}, true
	}
	return Category{}, false
}
