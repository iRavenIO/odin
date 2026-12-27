package resources

import (
	"context"
	"errors"

	"github.com/iRavenIO/odin/internal/mail"
)

// Mail connects, signs in and sends one message to the address to.
func (t *Tester) Mail(ctx context.Context, c mail.Config, to string, allowPrivate bool) string {
	c.Roots = t.Roots
	return t.run(ctx, func(p *probe) (string, error) {
		text := mail.Builtin(mail.Test, "en")
		err := mail.Send(p.ctx, t.dialer(p, allowPrivate, c.Encryption == mail.None), c, to, text.Subject, text.Text)
		if errors.Is(err, mail.ErrCredentials) {
			return WrongCredentials, err
		}
		return "", err
	})
}
