package smartrouting

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/pmezard/go-difflib/difflib"
	"gopkg.in/yaml.v3"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// NoPolicyRevision is the revision of a project without a policy file.
const NoPolicyRevision = "none"

// Edit actions a user can direct.
const (
	EditAdd    = "add"
	EditUpdate = "update"
	EditRemove = "remove"
)

// Edit failure classes, for callers that map them to API errors.
var (
	ErrStaleRevision    = errors.New("routing policy changed since it was read; read it again and retry")
	ErrInvalidEdit      = errors.New("invalid routing policy edit")
	ErrUnreadablePolicy = errors.New("current routing policy cannot be read")
)

// PolicyState is the canonical project policy and the revision an edit must name.
type PolicyState struct {
	Path       string         `json:"path"`
	Exists     bool           `json:"exists"`
	Revision   string         `json:"revision"`
	Categories []CategoryView `json:"categories"`
}

// CategoryView is one category as it applies, with built-in defaults filled in.
type CategoryView struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	BuiltIn     bool     `json:"builtIn"`
	Selection   string   `json:"selection,omitempty" enum:"balanced,ordered"`
	Choices     []Choice `json:"choices"`
}

// EditInput describes one user-directed category change.
type EditInput struct {
	Action           string    `json:"action" enum:"add,update,remove" description:"add a project category, update a category's description or choices, or remove a project category."`
	Category         string    `json:"category" description:"Category ID."`
	Description      *string   `json:"description,omitempty" description:"New guidance for when to use the category. Empty restores a built-in default."`
	Selection        *string   `json:"selection,omitempty" enum:"balanced,ordered" description:"How to select an approved choice. Balanced is the default."`
	Choices          *[]Choice `json:"choices,omitempty" description:"Replacement ordered choices. Empty clears a built-in's choices."`
	ExpectedRevision string    `json:"expectedRevision" description:"Revision from the policy read; a changed file refuses the edit."`
	DryRun           bool      `json:"dryRun,omitempty" description:"Validate and return the change without writing it."`
}

// EditResult summarizes what changed in the policy file.
type EditResult struct {
	Path             string   `json:"path"`
	Applied          bool     `json:"applied"`
	PreviousRevision string   `json:"previousRevision"`
	Revision         string   `json:"revision"`
	Changes          []string `json:"changes"`
	Diff             string   `json:"diff"`
	Warning          string   `json:"warning,omitempty" description:"Set when the policy was replaced but could not be confirmed as flushed to disk."`
}

var editMu sync.Mutex

// ReadState reads the policy with its revision for a later Edit.
func ReadState(ctx context.Context, projectRoot string) (PolicyState, error) {
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return PolicyState{}, errors.Errorf("%w: open project root: %w", ErrUnreadablePolicy, err)
	}
	defer func() { _ = root.Close() }()
	data, exists, err := readCurrent(ctx, root)
	if err != nil {
		return PolicyState{}, err
	}
	policy := Policy{}
	if exists {
		if policy, err = parse(data); err != nil {
			return PolicyState{}, errors.Errorf("%w: %s: %w", ErrUnreadablePolicy, PolicyPath, err)
		}
	}
	state := PolicyState{Path: PolicyPath, Exists: exists, Revision: revisionOf(data, exists)}
	for _, c := range policy.Categories() {
		if c.Choices == nil {
			c.Choices = []Choice{}
		}
		state.Categories = append(state.Categories, CategoryView{
			ID: c.ID, Description: c.Description, BuiltIn: isBuiltIn(c.ID), Selection: c.selectionMode(), Choices: c.Choices,
		})
	}
	return state, nil
}

// Edit applies one category change to the canonical policy if it is still at ExpectedRevision.
func Edit(ctx context.Context, projectRoot string, in EditInput) (EditResult, error) {
	if err := validateEditInput(in); err != nil {
		return EditResult{}, err
	}
	editMu.Lock()
	defer editMu.Unlock()
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return EditResult{}, errors.Errorf("%w: open project root: %w", ErrUnreadablePolicy, err)
	}
	defer func() { _ = root.Close() }()
	before, exists, err := readCurrent(ctx, root)
	if err != nil {
		return EditResult{}, err
	}
	previous := revisionOf(before, exists)
	if previous != in.ExpectedRevision {
		return EditResult{}, ErrStaleRevision
	}
	current := Policy{}
	if exists {
		if current, err = parse(before); err != nil {
			return EditResult{}, errors.Errorf("%w: %s: %w", ErrUnreadablePolicy, PolicyPath, err)
		}
	}
	after, changes, err := applyEdit(before, current, in)
	if err != nil {
		return EditResult{}, err
	}
	if len(after) > maxPolicyBytes {
		return EditResult{}, errors.Errorf("%w: policy would exceed %d bytes", ErrInvalidEdit, maxPolicyBytes)
	}
	if _, err := parse(after); err != nil {
		return EditResult{}, errors.Errorf("%w: %w", ErrInvalidEdit, err)
	}
	result := EditResult{Path: PolicyPath, PreviousRevision: previous, Revision: previous, Changes: changes}
	if exists && bytes.Equal(before, after) || len(changes) == 0 {
		result.Changes = []string{}
		return result, nil
	}
	result.Diff = unifiedDiff(before, after, exists)
	if in.DryRun {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return EditResult{}, err
	}
	flushErr, err := writeAtomically(ctx, root, after, previous)
	if err != nil {
		return EditResult{}, err
	}
	result.Applied = true
	result.Revision = revisionOf(after, true)
	if flushErr != nil {
		result.Warning = flushErr.Error()
	}
	return result, nil
}

func validateEditInput(in EditInput) error {
	if strings.TrimSpace(in.ExpectedRevision) == "" {
		return errors.Errorf("%w: expectedRevision is required; read the policy first", ErrInvalidEdit)
	}
	if len(in.Category) > 63 || !categoryID.MatchString(in.Category) {
		return errors.Errorf("%w: invalid category ID %q: use lowercase letters, digits, and hyphens (1–63 characters)", ErrInvalidEdit, in.Category)
	}
	builtIn := isBuiltIn(in.Category)
	if in.Selection != nil && *in.Selection != SelectionBalanced && *in.Selection != SelectionOrdered {
		return errors.Errorf("%w: selection must be balanced or ordered", ErrInvalidEdit)
	}
	switch in.Action {
	case EditAdd:
		if builtIn {
			return errors.Errorf("%w: %q is built in; use update to configure it", ErrInvalidEdit, in.Category)
		}
		if in.Description == nil || in.Choices == nil {
			return errors.Errorf("%w: a new category needs a description and at least one choice", ErrInvalidEdit)
		}
	case EditUpdate:
		if in.Description == nil && in.Choices == nil && in.Selection == nil {
			return errors.Errorf("%w: update needs a description, choices, or selection", ErrInvalidEdit)
		}
	case EditRemove:
		if builtIn {
			return errors.Errorf("%w: built-in category %q cannot be removed", ErrInvalidEdit, in.Category)
		}
		if in.Description != nil || in.Choices != nil || in.Selection != nil {
			return errors.Errorf("%w: remove takes no description, choices, or selection", ErrInvalidEdit)
		}
	default:
		return errors.Errorf("%w: action must be add, update, or remove", ErrInvalidEdit)
	}
	return nil
}

func readCurrent(ctx context.Context, root *os.Root) ([]byte, bool, error) {
	data, err := readPolicy(ctx, root)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, false, ctxErr
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, errors.Errorf("%w: %s: %w", ErrUnreadablePolicy, PolicyPath, err)
	}
	return data, true, nil
}

func revisionOf(data []byte, exists bool) string {
	if !exists {
		return NoPolicyRevision
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func isBuiltIn(id string) bool { return id == Fast || id == General }

func applyEdit(before []byte, current Policy, in EditInput) ([]byte, []string, error) {
	var doc yaml.Node
	if len(before) == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
		setValue(doc.Content[0], "version", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "1"})
	} else if err := yaml.Unmarshal(before, &doc); err != nil {
		return nil, nil, errors.Errorf("%w: %s: %w", ErrUnreadablePolicy, PolicyPath, err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.Errorf("%w: %s: top level must be a mapping", ErrUnreadablePolicy, PolicyPath)
	}
	list := valueOf(doc.Content[0], "categories")
	if list == nil || list.Kind != yaml.SequenceNode {
		list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		setValue(doc.Content[0], "categories", list)
	}
	index := slices.IndexFunc(list.Content, func(item *yaml.Node) bool {
		id := valueOf(item, "id")
		return id != nil && id.Value == in.Category
	})
	old, known := current.category(in.Category)
	var changes []string
	switch in.Action {
	case EditAdd:
		if known {
			return nil, nil, errors.Errorf("%w: category %q already exists; use update", ErrInvalidEdit, in.Category)
		}
		added := Category{ID: in.Category, Description: strings.TrimSpace(*in.Description), Choices: *in.Choices}
		if in.Selection != nil {
			added.Selection = *in.Selection
		}
		var item yaml.Node
		if err := item.Encode(added); err != nil {
			return nil, nil, errors.Errorf("encode category: %w", err)
		}
		if len(list.Content) == 0 {
			list.Style = 0
		}
		list.Content = append(list.Content, &item)
		changes = append(changes, fmt.Sprintf("Added category %q with choices %s.", in.Category, describeChoices(added.Choices)))
		if added.Selection == SelectionOrdered {
			changes = append(changes, fmt.Sprintf("Set %q selection to ordered.", in.Category))
		}
	case EditUpdate:
		if !known {
			return nil, nil, errors.Errorf("%w: category %q does not exist; use add", ErrInvalidEdit, in.Category)
		}
		if index < 0 {
			item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setValue(item, "id", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: in.Category})
			list.Content = append(list.Content, item)
			index = len(list.Content) - 1
		}
		item := list.Content[index]
		if in.Selection != nil && *in.Selection != old.selectionMode() {
			if *in.Selection == SelectionBalanced {
				removeKey(item, "selection")
			} else {
				setValue(item, "selection", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: *in.Selection})
			}
			changes = append(changes, fmt.Sprintf("Changed %q selection from %s to %s.", in.Category, old.selectionMode(), *in.Selection))
		}
		if in.Description != nil {
			description := strings.TrimSpace(*in.Description)
			if description == "" {
				removeKey(item, "description")
			} else {
				setValue(item, "description", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: description})
			}
			if updated, _ := (Policy{categories: []Category{{ID: in.Category, Description: description}}}).category(in.Category); updated.Description != old.Description {
				changes = append(changes, fmt.Sprintf("Changed %q guidance from %q to %q.", in.Category, old.Description, updated.Description))
			}
		}
		if in.Choices != nil {
			if len(*in.Choices) == 0 {
				removeKey(item, "choices")
			} else {
				var choices yaml.Node
				if err := choices.Encode(*in.Choices); err != nil {
					return nil, nil, errors.Errorf("encode choices: %w", err)
				}
				setValue(item, "choices", &choices)
			}
			if !slices.Equal(old.Choices, *in.Choices) {
				changes = append(changes, fmt.Sprintf("Changed %q choices from %s to %s.", in.Category, describeChoices(old.Choices), describeChoices(*in.Choices)))
			}
		}
	case EditRemove:
		if index < 0 {
			return nil, nil, errors.Errorf("%w: category %q does not exist", ErrInvalidEdit, in.Category)
		}
		list.Content = slices.Delete(list.Content, index, index+1)
		changes = append(changes, fmt.Sprintf("Removed category %q (choices were %s).", in.Category, describeChoices(old.Choices)))
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, nil, errors.Errorf("encode policy: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, nil, errors.Errorf("encode policy: %w", err)
	}
	return out.Bytes(), changes, nil
}

func valueOf(mapping *yaml.Node, key string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func setValue(mapping *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			value.HeadComment, value.LineComment = mapping.Content[i+1].HeadComment, mapping.Content[i+1].LineComment
			mapping.Content[i+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

func removeKey(mapping *yaml.Node, key string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content = slices.Delete(mapping.Content, i, i+2)
			return
		}
	}
}

func describeChoices(choices []Choice) string {
	if len(choices) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(choices))
	for _, c := range choices {
		part := string(c.Harness) + " / " + c.Model
		if c.Effort != "" {
			part += " (effort " + c.Effort
			if c.HigherEffort != "" {
				part += ", higher " + c.HigherEffort
			}
			part += ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

func unifiedDiff(before, after []byte, exists bool) string {
	from := "a/" + PolicyPath
	if !exists {
		from = "/dev/null"
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(string(before)), B: difflib.SplitLines(string(after)),
		FromFile: from, ToFile: "b/" + PolicyPath, Context: 3,
	})
	if err != nil {
		return ""
	}
	return diff
}

func writeAtomically(ctx context.Context, root *os.Root, data []byte, expected string) (flushErr, err error) {
	mode := fs.FileMode(0o644)
	createdDir := false
	dir, statErr := root.Lstat(".ao")
	switch {
	case errors.Is(statErr, fs.ErrNotExist):
		if err := root.Mkdir(".ao", 0o755); err != nil {
			return nil, errors.Errorf("create .ao: %w", err)
		}
		createdDir = true
	case statErr != nil:
		return nil, errors.Errorf("inspect .ao: %w", statErr)
	case !dir.IsDir():
		return nil, errors.Errorf("%w: .ao must be a directory, not a symlink", ErrUnreadablePolicy)
	}
	if info, err := root.Lstat(PolicyPath); err == nil {
		mode = info.Mode().Perm()
	}
	temp := ".ao/.routing.yaml." + strings.ToLower(rand.Text()) + ".tmp"
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, errors.Errorf("create temporary policy: %w", err)
	}
	defer func() {
		if err != nil {
			_ = root.Remove(temp)
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, errors.Errorf("write temporary policy: %w", err)
	}
	current, exists, err := readCurrent(ctx, root)
	if err != nil {
		return nil, err
	}
	if revisionOf(current, exists) != expected {
		return nil, ErrStaleRevision
	}
	if err = root.Rename(temp, PolicyPath); err != nil {
		return nil, errors.Errorf("replace policy: %w", err)
	}
	flushErr = syncDir(root, ".ao")
	if flushErr == nil && createdDir {
		flushErr = syncDir(root, ".")
	}
	return flushErr, nil
}

// syncDir is a variable so a test can make a flush fail after the rename.
var syncDir = syncDirOnDisk

func syncDirOnDisk(root *os.Root, name string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := root.Open(name)
	if err != nil {
		return errors.Errorf("policy replaced, but %s could not be opened to flush it to disk: %w", name, err)
	}
	err = dir.Sync()
	if closeErr := dir.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Errorf("policy replaced, but flushing %s to disk failed: %w", name, err)
	}
	return nil
}
