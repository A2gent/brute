package agent

import (
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/session"
)

const (
	provisionalCharsPerToken = 4
	provisionalSaveInterval  = time.Second
)

var provisionalMetadataKeys = []string{metadataProvisionalOutputTokens, metadataProvisionalInputTokens, metadataProvisionalCachedTokens, metadataProvisionalBilledTokens}

type provisionalOutputTokens struct {
	manager   *session.Manager
	sess      *session.Session
	chars     int
	usage     llm.TokenUsage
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
	p.setOutput()
	p.save()
}

// observeUsage mirrors addTokenUsageMetadata for the in-flight call. usage is
// cumulative for this call, so each event replaces the previous one.
func (p *provisionalOutputTokens) observeUsage(usage llm.TokenUsage) {
	if p.sess == nil || usage == p.usage {
		return
	}
	p.usage = usage
	p.setOutput()
	metadataSetFloat(p.sess, metadataProvisionalBilledTokens, float64(usage.InputTokens))
	metadataSetFloat(p.sess, metadataProvisionalCachedTokens, float64(usage.CachedInputTokens))
	contextTokens := usage.ContextTokens
	if contextTokens == 0 {
		contextTokens = usage.InputTokens
	}
	newInput := float64(contextTokens)
	if prevContext := metadataFloat(p.sess.Metadata, metadataCurrentContextTokens); prevContext > 0 {
		newInput -= prevContext
	}
	if newInput < 0 {
		newInput = 0
	}
	metadataSetFloat(p.sess, metadataProvisionalInputTokens, newInput)
	p.save()
}

func (p *provisionalOutputTokens) setOutput() {
	output := p.chars / provisionalCharsPerToken
	if p.usage.OutputTokens > output {
		output = p.usage.OutputTokens
	}
	metadataSetFloat(p.sess, metadataProvisionalOutputTokens, float64(output))
}

func (p *provisionalOutputTokens) save() {
	if p.manager == nil || time.Since(p.lastSave) < provisionalSaveInterval {
		return
	}
	p.lastSave = time.Now()
	if p.manager.SaveMetadataKeys(p.sess.ID, p.patch()) == nil {
		p.persisted = true
	}
}

func (p *provisionalOutputTokens) patch() map[string]interface{} {
	patch := make(map[string]interface{}, len(provisionalMetadataKeys))
	for _, key := range provisionalMetadataKeys {
		patch[key] = p.sess.Metadata[key]
	}
	return patch
}

func (p *provisionalOutputTokens) clear() {
	if p.sess == nil || p.sess.Metadata == nil {
		return
	}
	for _, key := range provisionalMetadataKeys {
		delete(p.sess.Metadata, key)
	}
	if p.persisted && p.manager != nil {
		p.manager.SaveMetadataKeys(p.sess.ID, p.patch())
	}
}
