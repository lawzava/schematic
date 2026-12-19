package egress

import (
	"context"
	"errors"
	"net/url"
)

// Outcomes of a prod call, as Meta.Outcome.
const (
	MetaSent   = "sent"
	MetaFailed = "failed"
)

func (e *Egress) recordMeta(ctx context.Context, m Meta) {
	m.At = e.cfg.Now().UTC()
	e.cfg.Prod.Meta.Record(ctx, m)
}

// deliver hands a validated prod email to the mail transport. Nothing is kept
// of the message, only that it went to the mail server.
func (e *Egress) deliver(ctx context.Context, m Message) (Receipt, error) {
	mail := e.cfg.Prod.Mail
	if mail == nil {
		e.recordMeta(ctx, Meta{Source: m.Source, Kind: "email", Outcome: MetaFailed, Error: "no mail transport"})
		return Receipt{}, ErrNoMailTransport
	}
	meta := Meta{Source: m.Source, Kind: "email", Host: mail.Host()}
	if err := mail.Deliver(ctx, m); err != nil {
		// The transport's own text can quote what the server answered, which
		// may echo the credential: only the class is kept and returned.
		meta.Outcome, meta.Error = MetaFailed, errorClass(err)
		e.recordMeta(ctx, meta)
		return Receipt{}, &sendError{what: "delivering the email to " + mail.Host() + " failed", class: meta.Error}
	}
	meta.Outcome = MetaSent
	e.recordMeta(ctx, meta)
	return Receipt{}, nil
}

// sendProd makes a validated prod request. The dial guard of the prod
// transport refuses every non-public address; the draft allowlist is not
// consulted.
func (e *Egress) sendProd(ctx context.Context, method string, u *url.URL, r Request) (*Response, error) {
	if r.Hold {
		return nil, errors.New("egress: the request was held and prod never records a request instead of sending it")
	}
	meta := Meta{Source: r.Source, Kind: "request", Host: u.Host, Method: method}
	resp, err := e.send(ctx, e.prodClient, method, u, r)
	if err != nil {
		meta.Outcome, meta.Error = MetaFailed, sendErrorClass(err)
		e.recordMeta(ctx, meta)
		return nil, err
	}
	meta.Outcome, meta.Status = MetaSent, resp.Status
	e.recordMeta(ctx, meta)
	return resp, nil
}
