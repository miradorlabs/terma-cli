package shellrc

import "testing"

func TestSourcesBashrc(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		". ~/.bashrc\n":                                            true,
		"source ~/.bashrc\n":                                       true,
		"source \"$HOME/.bashrc\"\n":                               true,
		"[ -f ~/.bashrc ] && . ~/.bashrc\n":                        true,
		"[[ -f ~/.bashrc ]] && . ~/.bashrc\n":                      true,
		"if [ -f ~/.bashrc ]; then . ~/.bashrc; fi\n":              true,
		"  [[ -f ~/.bashrc ]] && . ~/.bashrc\n":                    true,
		"\tif [ -f ~/.bashrc ]; then . ~/.bashrc; fi\n":            true,
		"  [[ -n ${SSH_CONNECTION:-} ]] && . ~/.bashrc\n":          false,
		"[ -n \"$PS1\" ] && . ~/.bashrc\n":                         false,
		"[[ -f \"$HOME/.bashrc\" ]] && source \"$HOME/.bashrc\"\n": true,
		"  . ~/.bashrc\n":                                          false,
		"# . ~/.bashrc\n":                                          false,
		"export EDITOR=vim\n":                                      false,
		". ~/.bashrc.local\n":                                      false,
		"if [ -n \"$BASH_VERSION\" ]; then\n    if [ -f \"$HOME/.bashrc\" ]; then\n\t. \"$HOME/.bashrc\"\n    fi\nfi\n": false,
	} {
		if got := sourcesBashrc([]byte(text)); got != want {
			t.Errorf("sourcesBashrc(%q) = %v, want %v", text, got, want)
		}
	}
}
