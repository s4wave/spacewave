package web_entrypoint_index

// ImportMap is the <importmap> tag contents.
type ImportMap struct {
	// Imports maps module specifiers to resolved URLs.
	Imports map[string]string `json:"imports"`
}
