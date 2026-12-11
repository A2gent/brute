package agent

import (
	"time"

	"github.com/A2gent/brute/internal/session"
)

const (
	provisionalCharsPerToken = 4
	provisionalSaveInterval  = time.Second
)

type provisionalOutputTokens struct {
	manager   *session.Manager
	sess      *session.Session
	chars     int
	lastSave  time.Time
	persisted bool
}

func newProvisionalOutputTokens(manager *session.Manager, sess *session.Session) *provisionalOutputTokens {
	return &provisionalOutputTokens{manager: manager, sess: sess}
}

// add exposes an estimate of streamed output so session lists grow live; the
// real usage replaces it once the response completes (see clear).
func (p *provisionalOutputTokens) add(delta string) {
	if p.sess == nil || delta == "" {
		return
	}
	p.chars += len(delta)
	metadataSetFloat(p.sess, metadataProvisionalOutputTokens, float64(p.chars/provisionalCharsPerToken))
	if p.manager == nil || time.Since(p.lastSave) < provisionalSaveInterval {
		return
	}
	p.lastSave = time.Now()
	if p.manager.Save(p.sess) == nil {
		p.persisted = true
	}
}

func (p *provisionalOutputTokens) clear() {
	if p.sess == nil || p.sess.Metadata == nil {
		return
	}
	delete(p.sess.Metadata, metadataProvisionalOutputTokens)
	if p.persisted && p.manager != nil {
		p.manager.Save(p.sess)
	}
}
