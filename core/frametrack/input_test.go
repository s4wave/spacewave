package frametrack

import "testing"

// TestInputValidate checks every Input event variant accepted and rejected on a
// display control stream.
func TestInputValidate(t *testing.T) {
	valid := []*Input{
		{Event: &Input_Pointer{Pointer: &PointerInput{X: 0.5, Y: 0.5}}},
		{Event: &Input_Key{Key: &KeyInput{Code: "KeyA", Key: "a", Pressed: true}}},
		{Event: &Input_Ack{Ack: &FrameAck{GroupSequence: 1, FrameSequence: 2, ViewerWaitUs: 500}}},
		{Event: &Input_Resize{Resize: &DisplayResize{Width: 1280, Height: 720, ScaleMilli: 2000}}},
	}
	for i, in := range valid {
		if err := in.Validate(); err != nil {
			t.Fatalf("valid[%d] failed Validate: %v", i, err)
		}
	}

	invalid := []*Input{
		{},
		{Event: &Input_Pointer{Pointer: &PointerInput{X: 1.5, Y: 0.5}}},
		{Event: &Input_Key{Key: &KeyInput{}}},
		{Event: &Input_Ack{Ack: nil}},
		{Event: &Input_Resize{Resize: &DisplayResize{Width: 0, Height: 720}}},
	}
	for i, in := range invalid {
		if err := in.Validate(); err == nil {
			t.Fatalf("invalid[%d] unexpectedly passed Validate", i)
		}
	}
}
