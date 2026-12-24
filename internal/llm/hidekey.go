package llm

import (
	"errors"
	"strings"
)

// A cloud service can repeat what it was sent in its error ("invalid x-api-key: sk-..."). That text is kept with the
// task or chat, shown on the page and written to diagnostics, so the key is taken out of it here, where the key is
// known, and a long message is cut.

const keyGone = "(hidden)"

// shortMsg cuts a service's error text to a size worth showing.
func shortMsg(s string) string {
	if len(s) > 500 {
		s = strings.ToValidUTF8(s[:500], "") // not half a character
	}
	return s
}

type hiddenKeyErr struct {
	msg string
	err error
}

func (e *hiddenKeyErr) Error() string { return e.msg }
func (e *hiddenKeyErr) Unwrap() error { return e.err }

// keyHidden returns err with the key taken out of its text. The cause stays reachable for errors.Is and errors.As.
func keyHidden(err error, key string) error {
	if err == nil || len(key) < 6 || !strings.Contains(err.Error(), key) {
		return err
	}
	var ce *claudeError
	if errors.As(err, &ce) {
		ce.Message = strings.ReplaceAll(ce.Message, key, keyGone)
	}
	var oe *openRouterError
	if errors.As(err, &oe) {
		oe.Message = strings.ReplaceAll(oe.Message, key, keyGone)
	}
	if !strings.Contains(err.Error(), key) {
		return err
	}
	return &hiddenKeyErr{msg: strings.ReplaceAll(err.Error(), key, keyGone), err: err}
}
