package os_build

import "bytes"

// shellPrompts are the endings of a root shell prompt on a serial console.
var shellPrompts = [][]byte{[]byte("# "), []byte("root@"), []byte("~ #")}

// maxShellPrompt is the length of the longest entry of shellPrompts.
const maxShellPrompt = len("root@")

// qemuConsole is the serial log of one boot and the prompts found in it. Each
// write is searched once, with the few bytes before it that can hold the start
// of a prompt.
type qemuConsole struct {
	// loginPrompt is the text that asks for a user name.
	loginPrompt []byte
	// log is everything the console wrote.
	log bytes.Buffer
	// sawLogin reports whether loginPrompt appeared.
	sawLogin bool
	// loginEnd is the offset in log after the latest login prompt.
	loginEnd int
	// sawShell reports whether a shell prompt followed the latest login prompt.
	sawShell bool
}

// write appends chunk to the log and updates the prompts.
func (c *qemuConsole) write(chunk []byte) {
	// Append the chunk.
	start := c.log.Len()
	_, _ = c.log.Write(chunk)
	text := c.log.Bytes()

	// Find the latest login prompt that ends in the chunk.
	if len(c.loginPrompt) > 0 {
		from := max(c.loginEnd, start-len(c.loginPrompt)+1)
		if idx := bytes.LastIndex(text[from:], c.loginPrompt); idx >= 0 {
			c.sawLogin, c.sawShell = true, false
			c.loginEnd = from + idx + len(c.loginPrompt)
		}
	}

	// Find a shell prompt after it.
	if !c.sawLogin || c.sawShell {
		return
	}
	tail := text[max(c.loginEnd, start-maxShellPrompt+1):]
	for _, prompt := range shellPrompts {
		if bytes.Contains(tail, prompt) {
			c.sawShell = true
			return
		}
	}
}
