package forge_lib_util_inputfs

import "testing"

// TestValidateName accepts plain names and refuses ones that would leave the
// checkout root or add to a runtime's option list.
func TestValidateName(t *testing.T) {
	for _, name := range []string{"boot", "a b", "tools-1.2", "x=1"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", ".git", "a/b", "a\\b", "x,path=.", "a\nb", "a\x00b", "a\x7f"} {
		if err := ValidateName(name); err == nil {
			t.Errorf("%q: name was accepted", name)
		}
	}
}
