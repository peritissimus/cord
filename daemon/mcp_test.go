package main

import "testing"

func TestTypeCommand(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"hello world", `input text 'hello%sworld'`},
		{"it's", `input text 'it'\''s'`},
		{"a\nb", `input text 'a'; input keyevent KEYCODE_ENTER; input text 'b'`},
		{"a\n\nb", `input text 'a'; input keyevent KEYCODE_ENTER; input keyevent KEYCODE_ENTER; input text 'b'`},
		{"a\r\nb\rc", `input text 'a'; input keyevent KEYCODE_ENTER; input text 'b'; input keyevent KEYCODE_ENTER; input text 'c'`},
		{"\nx\n", `input keyevent KEYCODE_ENTER; input text 'x'; input keyevent KEYCODE_ENTER`},
		{"a\tb", `input text 'a'; input keyevent KEYCODE_TAB; input text 'b'`},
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
