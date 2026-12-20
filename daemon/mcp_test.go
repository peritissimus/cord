package main

import "testing"

func TestTypeCommand(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"hello world", `input -d 0 text 'hello%sworld'`},
		{"it's", `input -d 0 text 'it'\''s'`},
		{"a\nb", `input -d 0 text 'a'; input -d 0 keyevent KEYCODE_ENTER; input -d 0 text 'b'`},
		{"a\n\nb", `input -d 0 text 'a'; input -d 0 keyevent KEYCODE_ENTER; input -d 0 keyevent KEYCODE_ENTER; input -d 0 text 'b'`},
		{"a\r\nb\rc", `input -d 0 text 'a'; input -d 0 keyevent KEYCODE_ENTER; input -d 0 text 'b'; input -d 0 keyevent KEYCODE_ENTER; input -d 0 text 'c'`},
		{"\nx\n", `input -d 0 keyevent KEYCODE_ENTER; input -d 0 text 'x'; input -d 0 keyevent KEYCODE_ENTER`},
		{"a\tb", `input -d 0 text 'a'; input -d 0 keyevent KEYCODE_TAB; input -d 0 text 'b'`},
	}
	for _, c := range cases {
		got, err := typeCommand(c.in)
		if err != nil {
			t.Errorf("typeCommand(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("typeCommand(%q)\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"", "café", "a\x07b"} {
		if _, err := typeCommand(bad); err == nil {
			t.Errorf("typeCommand(%q): want error", bad)
		}
	}
}
