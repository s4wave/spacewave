package spacewave_chat_content

import "testing"

func BenchmarkChatContentValidate(b *testing.B) {
	ev := &ChatEvent{
		Type:        "m.room.message",
		ContentJson: `{"msgtype":"m.text","body":"hello spacewave world"}`,
	}
	sc := &ChatStateChange{
		Type:        "m.room.topic",
		StateKey:    "main",
		ContentJson: `{"topic":"engineering sync"}`,
	}

	b.Run("ChatEvent", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := ev.Validate(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ChatStateChange", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := sc.Validate(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
