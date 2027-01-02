package os_build

import "testing"

// TestQEMUConsoleFindsPromptsSplitAcrossWrites verifies that a prompt is found
// wherever the console output is cut, and only after the latest login prompt.
func TestQEMUConsoleFindsPromptsSplitAcrossWrites(t *testing.T) {
	for _, tc := range []struct {
		text         string
		login, shell bool
	}{
		{text: "Linux version 7\n# not a shell\nhost login: ", login: true},
		{text: "host login: root\nroot@host", login: true, shell: true},
		{text: "host login: root\n~ # ", login: true, shell: true},
		{text: "host login: root\n# \nhost login: ", login: true},
		{text: "root@host logi"},
	} {
		// Cut the text at every offset and then into single bytes.
		for cut := range len(tc.text) + 1 {
			c := qemuConsole{loginPrompt: []byte("login:")}
			c.write([]byte(tc.text[:cut]))
			for i := cut; i < len(tc.text); i++ {
				c.write([]byte{tc.text[i]})
			}
			if c.sawLogin != tc.login || c.sawShell != tc.shell || c.log.String() != tc.text {
				t.Errorf("%q cut at %d: login %v, shell %v", tc.text, cut, c.sawLogin, c.sawShell)
			}
		}
	}
}

// TestQEMUConsoleWithoutLoginPrompt verifies that a console with no login prompt
// to look for accepts any write, even an empty one, and reports no login.
func TestQEMUConsoleWithoutLoginPrompt(t *testing.T) {
	// Write an empty chunk before and after text that ends in a shell prompt.
	var c qemuConsole
	for _, chunk := range []string{"", "root@host\n# ", ""} {
		c.write([]byte(chunk))
	}

	// The console logs the text without a login or a shell.
	if c.sawLogin || c.sawShell || c.log.String() != "root@host\n# " {
		t.Errorf("login %v, shell %v, log %q", c.sawLogin, c.sawShell, c.log.String())
	}
}
