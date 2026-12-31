package paper_printer_ipp

// attribute is a named list of values.
type attribute struct {
	// name is the attribute's keyword.
	name string
	// values contains one or more values.
	values []Value
}

// Group is a delimited list of attributes, such as those of one job.
type Group struct {
	// Tag is the group's delimiter.
	Tag Tag
	// attributes contains the attributes in order.
	attributes []attribute
}

// Add appends an attribute to the group.
func (g *Group) Add(name string, values ...Value) {
	g.attributes = append(g.attributes, attribute{name: name, values: values})
}

// Get returns the values of an attribute, or nil when the group lacks it.
func (g *Group) Get(name string) []Value {
	for i := range g.attributes {
		if g.attributes[i].name == name {
			return g.attributes[i].values
		}
	}
	return nil
}

// Int returns the first value of a number attribute, or 0.
func (g *Group) Int(name string) int32 {
	if values := g.Get(name); len(values) != 0 {
		return values[0].Int()
	}
	return 0
}

// Bool returns the first value of a boolean attribute, or false.
func (g *Group) Bool(name string) bool {
	values := g.Get(name)
	return len(values) != 0 && values[0].Tag == TagBoolean && len(values[0].Data) == 1 && values[0].Data[0] != 0
}

// String returns the first value of a string attribute, or "".
func (g *Group) String(name string) string {
	if values := g.Strings(name); len(values) != 0 {
		return values[0]
	}
	return ""
}

// Strings returns every value of a string attribute.
func (g *Group) Strings(name string) []string {
	values := g.Get(name)
	out := make([]string, 0, len(values))
	for _, value := range values {
		// The string syntaxes are 0x40 to 0x5f; the values below them are
		// numbers, and no-value answers.
		if value.Tag >= 0x40 {
			out = append(out, string(value.Data))
		}
	}
	return out
}
