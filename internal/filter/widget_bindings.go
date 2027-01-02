//go:build !lite && !liteweb

package filter

import (
	"bytes"
	"time"
)

type widgetBindings struct {
	keys   []string
	values map[string]widgetVariable
}

type widgetVariable struct {
	json    []byte
	expires time.Time
}

// The gateway owns keys and never mutates them after publication.
func (p *Processing) SetWidgetBindings(keys []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.widgets = nil
	if len(keys) == 0 {
		return
	}
	p.widgets = &widgetBindings{keys: keys, values: make(map[string]widgetVariable, len(keys))}
	for _, key := range keys {
		p.widgets.values[key] = widgetVariable{}
	}
}

func (p *Processing) WidgetBindings() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.widgets == nil {
		return nil
	}
	return p.widgets.keys
}

func (p *Processing) SetWidgetVariable(key string, raw []byte, expires time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.widgets == nil {
		return
	}
	if _, bound := p.widgets.values[key]; bound {
		if len(raw) > 4096 {
			raw = nil
		}
		p.widgets.values[key] = widgetVariable{json: bytes.Clone(raw), expires: expires}
	}
}

func (p *Processing) widgetSnapshot(key string, now time.Time) widgetVariable {
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.widgets != nil {
			if value := p.widgets.values[key]; now.Before(value.expires) {
				return value
			}
		}
	}
	return widgetVariable{}
}
