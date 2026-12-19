package os_kconfig

// FixtureSymbol defines one Kconfig symbol inside an in-memory FixtureEngine
// catalog for deterministic cross-platform unit testing.
type FixtureSymbol struct {
	// Domain identifies which Kconfig domain owns this symbol.
	Domain KconfigDomain
	// Name is the canonical prefixed Kconfig symbol name.
	Name string
	// Prompt is the human-readable Kconfig prompt shown in the catalog.
	Prompt string
	// Type classifies the symbol's Kconfig value type.
	Type SymbolType
	// Help holds optional Kconfig help text.
	Help string
	// MenuPath holds the ordered breadcrumb labels from root to this symbol.
	MenuPath []string
	// ChoiceGroupID identifies the enclosing choice group when non-empty.
	ChoiceGroupID string
	// DefaultValue holds the baseline Kconfig default value.
	DefaultValue string
	// DependsExpr holds the Kconfig depends-on expression (&&, ||, !, =y/=m/=n).
	DependsExpr string
	// Selects lists canonical symbols transitively selected when this symbol is enabled.
	Selects []string
	// Implies lists canonical symbols transitively implied when this symbol is enabled.
	Implies []string
	// RangeMin holds the inclusive lower bound when HasRange is true.
	RangeMin int64
	// RangeMax holds the inclusive upper bound when HasRange is true.
	RangeMax int64
	// HasRange reports whether RangeMin and RangeMax bound this symbol.
	HasRange bool
	// SourceFile holds the source-relative Kconfig file path.
	SourceFile string
	// SourceLine holds the 1-based line number in SourceFile.
	SourceLine uint32
}
