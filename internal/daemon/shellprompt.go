package daemon

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/terminal-share/terminal-share/internal/proto"
)

// The prompt of a shared terminal is marked (prompt_marker, e.g. "⇄ shared")
// so it cannot be mistaken for an ordinary one. The user's own startup files
// are not changed: bash is started with --rcfile pointing to a small file
// that runs ~/.bashrc and then adds the marker; zsh gets a ZDOTDIR whose
// files run the user's own and then add the marker. The marker is re-added
// before every prompt, so prompt frameworks that rebuild the prompt keep it.
// Other shells are started unchanged ($TERMINAL_SHARE_ID is set in all of
// them, for custom prompts).

const bashrc = `# terminal-share: ~/.bashrc, then a marker in the prompt.
if [ -f ~/.bashrc ]; then . ~/.bashrc; fi
__terminal_share_prompt() {
  local m="\[\e[1;35m\]${TERMINAL_SHARE_PROMPT}\[\e[0m\]"
  case "$PS1" in *"$TERMINAL_SHARE_PROMPT"*) return ;; esac
  case "$PS1" in
    *'\$ ') PS1="${PS1%'\$ '} ${m}"'\$ ' ;;
    *'$ ')  PS1="${PS1%'$ '} ${m}"'$ ' ;;
    *'# ')  PS1="${PS1%'# '} ${m}"'# ' ;;
    *)      PS1="${PS1}${m} " ;;
  esac
}
# F1 opens the help (a fuzzy finder of topics); Esc closes it.
if [ -n "$TERMINAL_SHARE_BIN" ]; then
  share-help() { "$TERMINAL_SHARE_BIN" help --print "$@"; }
  __terminal_share_help() { "$TERMINAL_SHARE_BIN" help; }
  bind -x '"\eOP": __terminal_share_help' 2>/dev/null
  bind -x '"\e[11~": __terminal_share_help' 2>/dev/null
fi
if [[ "$(declare -p PROMPT_COMMAND 2>/dev/null)" == "declare -a"* ]]; then
  PROMPT_COMMAND+=(__terminal_share_prompt)
else
  PROMPT_COMMAND="${PROMPT_COMMAND:+${PROMPT_COMMAND}
}__terminal_share_prompt"
fi
`

const zshenv = `# terminal-share: run the user's .zshenv from their own ZDOTDIR.
__terminal_share_zdotdir="$ZDOTDIR"
if [[ -n "$TERMINAL_SHARE_USER_ZDOTDIR" ]]; then ZDOTDIR="$TERMINAL_SHARE_USER_ZDOTDIR"; else unset ZDOTDIR; fi
[[ -f "${ZDOTDIR:-$HOME}/.zshenv" ]] && source "${ZDOTDIR:-$HOME}/.zshenv"
TERMINAL_SHARE_USER_ZDOTDIR="${ZDOTDIR-}"
ZDOTDIR="$__terminal_share_zdotdir"
unset __terminal_share_zdotdir
`

const zshrc = `# terminal-share: the user's .zshrc, then a marker at the end of the prompt line.
if [[ -n "$TERMINAL_SHARE_USER_ZDOTDIR" ]]; then ZDOTDIR="$TERMINAL_SHARE_USER_ZDOTDIR"; else unset ZDOTDIR; fi
unset TERMINAL_SHARE_USER_ZDOTDIR
[[ -f "${ZDOTDIR:-$HOME}/.zshrc" ]] && source "${ZDOTDIR:-$HOME}/.zshrc"
__terminal_share_prompt() {
  [[ "$RPROMPT" == *"$TERMINAL_SHARE_PROMPT"* ]] && return
  RPROMPT="${RPROMPT:+$RPROMPT }%B%F{magenta}${TERMINAL_SHARE_PROMPT}%f%b"
}
autoload -Uz add-zsh-hook
add-zsh-hook precmd __terminal_share_prompt
# F1 opens the help (a fuzzy finder of topics); Esc closes it.
if [[ -n "$TERMINAL_SHARE_BIN" ]]; then
  share-help() { "$TERMINAL_SHARE_BIN" help --print "$@" }
  # zle -I: the topic is printed above the prompt, which zsh then redraws.
  __terminal_share_help() { zle -I; "$TERMINAL_SHARE_BIN" help </dev/tty }
  zle -N __terminal_share_help
  bindkey '\eOP' __terminal_share_help
  bindkey '\e[11~' __terminal_share_help
fi
`

// promptShell adapts the shell command and environment so the prompt shows
// marker. It returns them unchanged for other shells or an empty marker.
func promptShell(argv, env []string, marker string) ([]string, []string) {
	if marker == "" || len(argv) == 0 {
		return argv, env
	}
	dir := filepath.Join(proto.RuntimeDir(), "shell")
	write := func(name, content string) bool {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return false
		}
		return os.WriteFile(p, []byte(content), 0o600) == nil
	}
	env = append(env, "TERMINAL_SHARE_PROMPT="+marker)
	if self, err := os.Executable(); err == nil {
		env = append(env, "TERMINAL_SHARE_BIN="+self)
	}
	switch filepath.Base(argv[0]) {
	case "bash":
		if len(argv) == 1 && write("bashrc", bashrc) {
			return []string{argv[0], "--rcfile", filepath.Join(dir, "bashrc"), "-i"}, env
		}
	case "zsh":
		if write("zsh/.zshenv", zshenv) && write("zsh/.zshrc", zshrc) {
			var out []string
			for _, kv := range env {
				if v, ok := strings.CutPrefix(kv, "ZDOTDIR="); ok {
					out = append(out, "TERMINAL_SHARE_USER_ZDOTDIR="+v)
					continue
				}
				out = append(out, kv)
			}
			return argv, append(out, "ZDOTDIR="+filepath.Join(dir, "zsh"))
		}
	}
	return argv, env
}

// atPrompt reports whether the terminal's cursor line is a shell prompt,
// ignoring the share's own marker (zsh shows it at the end of the line).
func (s *Session) atPrompt(line string) bool {
	if s.promptMarker != "" {
		line = strings.TrimRight(line, " ")
		line = strings.TrimSuffix(line, s.promptMarker)
	}
	return looksLikePrompt(line)
}
