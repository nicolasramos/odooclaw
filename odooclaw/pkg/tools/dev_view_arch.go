package tools

import (
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// The dev_view tool never asks the model for XML. This file turns a small typed
// request (view type, columns, order) into the inherited arch the Odoo ledger
// expects: <data><xpath .../></data>. Every anchor is read from the base view
// arch, so a view that does not have the expected containers is reported and
// nothing is proposed instead of writing an xpath that matches nothing.

// devViewFieldName is the technical field-name shape Odoo accepts. A value like
// "Margen (%)" is a label, not a field, and must be reported before proposing.
var devViewFieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// devViewOrder accepts one or more field names with an optional direction, the
// same syntax a list view default_order accepts.
var devViewOrder = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\s+(asc|desc))?(,\s*[A-Za-z_][A-Za-z0-9_]*(\s+(asc|desc))?)*$`)

// DevNewField is a field the view needs and the model does not have yet. The
// ledger gate rejects a new field without help, so the tool does the same.
type DevNewField struct {
	TType string
	Label string
	Help  string
}

// DevViewColumn is one column of the requested view. When New is set the field
// is created on the model first and the column then renders it.
type DevViewColumn struct {
	Field string
	Label string
	New   *DevNewField
}

// DevViewArch is the inherited arch plus the anchor it was built on, so the
// caller can report what changed without re-reading the base view.
type DevViewArch struct {
	Arch     string
	Anchor   string
	Position string
}

// labelText is the column label: the column's own label, then the new field's
// label, then nothing.
func (c DevViewColumn) labelText() string {
	if c.Label != "" {
		return c.Label
	}
	if c.New != nil {
		return c.New.Label
	}
	return ""
}

// devViewNode is the minimal element tree the builder needs: tag, attributes,
// ordered children and the parent link used for structural xpaths.
type devViewNode struct {
	tag      string
	attrs    map[string]string
	children []*devViewNode
	parent   *devViewNode
}

func devParseViewArch(arch string) (*devViewNode, error) {
	decoder := xml.NewDecoder(strings.NewReader(arch))
	var root *devViewNode
	var stack []*devViewNode
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the view arch is not valid XML: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			node := &devViewNode{tag: element.Name.Local, attrs: map[string]string{}}
			for _, attr := range element.Attr {
				node.attrs[attr.Name.Local] = attr.Value
			}
			if len(stack) == 0 {
				root = node
			} else {
				parent := stack[len(stack)-1]
				node.parent = parent
				parent.children = append(parent.children, node)
			}
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("the view arch is empty")
	}
	return root, nil
}

// firstDescendant walks the subtree in document order.
func (n *devViewNode) firstDescendant(tag string) *devViewNode {
	for _, child := range n.children {
		if child.tag == tag {
			return child
		}
		if found := child.firstDescendant(tag); found != nil {
			return found
		}
	}
	return nil
}

func (n *devViewNode) firstDescendantWithAttr(tag, attr, value string) *devViewNode {
	for _, child := range n.children {
		if child.tag == tag && child.attrs[attr] == value {
			return child
		}
		if found := child.firstDescendantWithAttr(tag, attr, value); found != nil {
			return found
		}
	}
	return nil
}

func (n *devViewNode) firstChildWithTag(tag string) *devViewNode {
	for _, child := range n.children {
		if child.tag == tag {
			return child
		}
	}
	return nil
}

// devFindContainer returns the root itself when it is one of the tags, so a
// view whose root is the container does not need a wrapper.
func devFindContainer(root *devViewNode, tags ...string) *devViewNode {
	for _, tag := range tags {
		if root.tag == tag {
			return root
		}
		if found := root.firstDescendant(tag); found != nil {
			return found
		}
	}
	return nil
}

// devFindFieldNode returns the first <field name="..."> inside node, the node
// itself included.
func devFindFieldNode(node *devViewNode, field string) *devViewNode {
	if node.tag == "field" && node.attrs["name"] == field {
		return node
	}
	for _, child := range node.children {
		if found := devFindFieldNode(child, field); found != nil {
			return found
		}
	}
	return nil
}

func (n *devViewNode) lastChildWithTag(tag string) *devViewNode {
	for i := len(n.children) - 1; i >= 0; i-- {
		if n.children[i].tag == tag {
			return n.children[i]
		}
	}
	return nil
}

// devNodePath is the structural xpath Odoo understands: the root element by
// name and every other step by tag, with the 1-based position among same-tag
// siblings only when it is not the first one, e.g. /form/sheet/group[1]/field[3].
func devNodePath(node *devViewNode) string {
	var steps []string
	for current := node; current != nil; current = current.parent {
		if current.parent == nil {
			steps = append(steps, current.tag)
			break
		}
		index := 0
		for _, sibling := range current.parent.children {
			if sibling.tag == current.tag {
				index++
			}
			if sibling == current {
				break
			}
		}
		if index > 1 {
			steps = append(steps, fmt.Sprintf("%s[%d]", current.tag, index))
		} else {
			steps = append(steps, current.tag)
		}
	}
	for i, j := 0, len(steps)-1; i < j; i, j = i+1, j-1 {
		steps[i], steps[j] = steps[j], steps[i]
	}
	return "/" + strings.Join(steps, "/")
}

// buildDevViewArch returns the inherited arch for the requested columns.
func buildDevViewArch(arch, viewType string, columns []DevViewColumn, order string) (DevViewArch, error) {
	return buildDevViewArchAfter(arch, viewType, columns, order, "")
}

// buildDevViewArchAfter is buildDevViewArch with an explicit anchor field: the
// columns land right after that field instead of at the view's computed
// insertion point. A requested anchor that the base view does not have is an
// error, never a silent fallback: the caller asked for a position, and placing
// the columns somewhere else is a different change.
func buildDevViewArchAfter(arch, viewType string, columns []DevViewColumn, order, anchorField string) (DevViewArch, error) {
	out := DevViewArch{}
	if len(columns) == 0 && order == "" {
		return out, fmt.Errorf("there is nothing to change: pass at least one column")
	}
	if order != "" {
		if viewType != "list" {
			return out, fmt.Errorf("order only applies to list views; a %s view cannot carry a default order", viewType)
		}
		if !devViewOrder.MatchString(order) {
			return out, fmt.Errorf("order must be a field name with an optional direction, e.g. date_order desc or name asc, id desc; got %q", order)
		}
	}
	root, err := devParseViewArch(arch)
	if err != nil {
		return out, err
	}

	var container *devViewNode
	var anchor *devViewNode
	var position string
	switch viewType {
	case "list":
		container = devFindContainer(root, "list", "tree")
		if container == nil {
			return out, fmt.Errorf("the view is not a list view: it has no <list> (or <tree>) element")
		}
		// Columns go after the last column of the list. A <control> or footer
		// that follows it stays last, so the list keeps its shape.
		anchor = container.lastChildWithTag("field")
		position = "after"
		if anchor == nil {
			anchor = container
			position = "inside"
		}
	case "form":
		container = devFindContainer(root, "form")
		if container == nil {
			return out, fmt.Errorf("the view is not a form view: it has no <form> element")
		}
		// A field must live inside a group or the sheet; a field directly under
		// <form> is not a valid Odoo arch.
		if group := container.firstDescendant("group"); group != nil {
			anchor = group
			position = "inside"
		} else {
			sheet := container.firstDescendant("sheet")
			if sheet == nil {
				return out, fmt.Errorf("the form view has no <group> or <sheet> to insert the fields into")
			}
			anchor = sheet.lastChildWithTag("field")
			position = "after"
			if anchor == nil {
				anchor = sheet
				position = "inside"
			}
		}
	case "kanban":
		container = devFindContainer(root, "kanban")
		if container == nil {
			return out, fmt.Errorf("the view is not a kanban view: it has no <kanban> element")
		}
		// Columns belong to the card, not to the kanban root: a field outside
		// the card template renders nothing.
		card := container.firstDescendantWithAttr("t", "t-name", "card")
		if card == nil {
			card = container.firstChildWithTag("t")
		}
		if card == nil {
			card = container
		}
		if len(card.children) > 0 {
			anchor = card.children[len(card.children)-1]
			position = "before"
		} else {
			anchor = card
			position = "inside"
		}
	default:
		return out, fmt.Errorf("unsupported view type %q: use list, form or kanban", viewType)
	}

	// An explicit anchor wins over the computed insertion point: the request
	// named the field to follow, so the columns go right after it.
	if anchorField != "" {
		requested := devFindFieldNode(container, anchorField)
		if requested == nil {
			return out, fmt.Errorf("the %s view has no field %q to insert after; read it with dev_inspect_view", viewType, anchorField)
		}
		anchor = requested
		position = "after"
	}

	anchorPath := devNodePath(anchor)
	parts := make([]string, 0, 2)
	if len(columns) > 0 {
		parts = append(parts, fmt.Sprintf(
			`<xpath expr='%s' position="%s">%s</xpath>`,
			anchorPath, position, devViewFieldElements(viewType, columns),
		))
	}
	if order != "" {
		parts = append(parts, fmt.Sprintf(
			`<xpath expr='%s' position="attributes"><attribute name="default_order">%s</attribute></xpath>`,
			devNodePath(container), devXMLEscape(order),
		))
	}
	out.Arch = "<data>" + strings.Join(parts, "") + "</data>"
	out.Anchor = anchorPath
	out.Position = position
	return out, nil
}

func devViewFieldElements(viewType string, columns []DevViewColumn) string {
	var b strings.Builder
	for _, column := range columns {
		if viewType == "kanban" {
			b.WriteString(`<div class="text-muted">`)
			b.WriteString(devViewFieldElement(column))
			b.WriteString(`</div>`)
			continue
		}
		b.WriteString(devViewFieldElement(column))
	}
	return b.String()
}

func devViewFieldElement(column DevViewColumn) string {
	label := column.labelText()
	if label == "" {
		return fmt.Sprintf(`<field name="%s"/>`, devXMLEscape(column.Field))
	}
	return fmt.Sprintf(`<field name="%s" string="%s"/>`, devXMLEscape(column.Field), devXMLEscape(label))
}

// devXMLEscape escapes the characters that break an XML attribute or text.
func devXMLEscape(value string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return replacer.Replace(value)
}

// devViewSlug turns a model or a title into an xmlid-safe fragment.
func devViewSlug(value string) string {
	var b strings.Builder
	previousUnderscore := false
	for _, r := range strings.ToLower(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			previousUnderscore = false
		default:
			if b.Len() > 0 && !previousUnderscore {
				b.WriteRune('_')
				previousUnderscore = true
			}
		}
	}
	return strings.Trim(b.String(), "_")
}
