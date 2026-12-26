package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// overlay is a window over the rest of the screen: text to read, or the list of models.
type overlay struct {
	title string
	// text lays out what there is to read in width columns. rows is what it gave for the width laid.
	text func(width int) []row
	rows []row
	laid int
	// request is the ID of the request the text is about, whose keys then work here as well.
	request string
	top     int
	height  int // of what is in sight, as last drawn
	models  *modelPicker
}

type modelChoice struct {
	provider, model string
	note            string
	ready           bool
}

// modelPicker chooses a provider and a model.
type modelPicker struct {
	all    []modelChoice
	filter string
	at     int
	top    int
}

func (a *TuiApp) openHelp() {
	a.overlay = &overlay{title: "Help", text: func(width int) []row {
		var out []row
		for line := range strings.SplitSeq(FormatHelpText(), "\n") {
			out = append(out, textRows(WrapWords(line, width), row{})...)
		}
		return out
	}}
}

// openRequest shows the whole of req.
func (a *TuiApp) openRequest(req ApprovalRequest) {
	a.overlay = &overlay{title: "Request", request: req.ID, text: func(width int) []row {
		return requestRows(&req, width, a.style)
	}}
}

func (a *TuiApp) openModels() {
	p := &modelPicker{}
	order := slices.Clone(a.secrets.ProviderOrder)
	for _, id := range a.state.Providers {
		if !slices.Contains(order, id) {
			order = append(order, id)
		}
	}
	for _, id := range order {
		view, known := a.secrets.Providers[id]
		usable := slices.Contains(a.state.Providers, id)
		models := slices.Clone(view.Models)
		if view.Model != "" && !slices.ContainsFunc(models, func(m vault.ProviderModelConfig) bool { return m.ID == view.Model }) {
			models = append([]vault.ProviderModelConfig{{ID: view.Model}}, models...)
		}
		if len(models) == 0 {
			models = []vault.ProviderModelConfig{{ID: view.DefaultModel}}
			if id == a.state.Provider {
				models[0].ID = a.state.Model
			}
		}
		for _, m := range models {
			choice := modelChoice{provider: id, model: m.ID, ready: usable && (!known || view.Configured)}
			if m.ContextWindow != nil && *m.ContextWindow > 0 {
				choice.note = FormatTokens(*m.ContextWindow)
			}
			if !choice.ready {
				choice.note = "no key"
			}
			if id == a.state.Provider && m.ID == a.state.Model {
				p.at = len(p.all)
			}
			p.all = append(p.all, choice)
		}
	}
	a.overlay = &overlay{title: "Model", models: p}
}

// choices are the models the filter leaves, and the filter itself as a model of the current provider.
func (p *modelPicker) choices(current string) []modelChoice {
	want := strings.ToLower(strings.TrimSpace(p.filter))
	if want == "" {
		return p.all
	}
	var out []modelChoice
	exact := false
	for _, c := range p.all {
		if strings.Contains(strings.ToLower(c.provider+" "+c.model), want) {
			out = append(out, c)
		}
		exact = exact || strings.EqualFold(c.model, want)
	}
	if !exact && current != "" && !strings.ContainsRune(want, ' ') {
		out = append(out, modelChoice{provider: current, model: strings.TrimSpace(p.filter), note: "as typed", ready: true})
	}
	return out
}

func (a *TuiApp) drawOverlay(c *canvas) {
	s, o := a.style, a.overlay
	width := min(c.w, 104)
	if o.models != nil {
		width = min(c.w, 78)
	}
	r := rect{(c.w - width) / 2, 0, width, c.h}
	if c.h >= 16 {
		r = rect{r.x, 1, width, c.h - 2}
	}
	if o.models != nil {
		r.h = min(r.h, max(8, min(len(o.models.all), 18)+5))
		r.y = max(0, (c.h-r.h)/3)
		c.fill(r, s.bg(colComposer))
		c.box(r, s, colWorking, s.Bold("Model"))
		a.drawModels(c, r.inset(2, 1))
		return
	}

	var foot []row
	req := a.overlayRequest()
	if req != nil {
		foot = answerButtons(req, answerByLetter, "", width-4, s)
	}
	foot = append(foot, row{text: s.Dim("j k scroll · esc close")})
	c.fill(r, s.bg(colComposer))
	c.box(r, s, colWorking, s.Bold(o.title))
	in := r.inset(2, 1)
	if o.rows == nil || o.laid != in.w {
		o.rows, o.laid = o.text(in.w), in.w
	}
	rows := o.rows
	o.height = max(0, in.h-len(foot)-1)
	o.top = max(0, min(o.top, len(rows)-o.height))
	c.rows(rect{in.x, in.y, in.w, o.height}, rows, o.top)
	if below := len(rows) - o.top - o.height; below > 0 {
		foot[len(foot)-1].right = s.AttentionText(fmt.Sprintf("%d more lines below", below))
	}
	c.rows(rect{in.x, in.y + in.h - len(foot), in.w, len(foot)}, foot, 0)
}

func (a *TuiApp) drawModels(c *canvas, r rect) {
	s, p := a.style, a.overlay.models
	filter := s.field(p.filter)
	if p.filter == "" {
		filter.text += s.Dim("filter, or a model's ID")
	}
	c.row(r.x, r.y, r.w, filter)
	list := p.choices(a.state.Provider)
	p.at = max(0, min(p.at, len(list)-1))
	rows := make([]row, len(list))
	for i, m := range list {
		mark := " "
		if m.provider == a.state.Provider && m.model == a.state.Model {
			mark = s.Blue("●")
		}
		name := SanitizeInlineText(m.model)
		if !m.ready {
			name = s.Dim(name)
		}
		rows[i] = row{text: mark + " " + s.Dim(fmt.Sprintf("%-12s", SanitizeInlineText(m.provider))) + " " + name, right: s.Dim(m.note)}
		if i == p.at {
			rows[i].bg = s.bg(colActive)
			if !s.enabled {
				rows[i].text = "›" + rows[i].text
			}
		}
	}
	body := rect{r.x, r.y + 1, r.w, max(0, r.h-2)}
	p.top = keepVisible(p.top, p.at, p.at+1, body.h, len(rows))
	c.rows(body, rows, p.top)
	c.put(r.x, r.y+r.h-1, r.w, s.Dim("↑ ↓ choose · ⏎ switch · esc close"))
}

// overlayRequest is the request whose text is being read, while that is the one that waits.
func (a *TuiApp) overlayRequest() *ApprovalRequest {
	if a.overlay == nil {
		return nil
	}
	return a.waitingRequest(a.overlay.request)
}

func (a *TuiApp) overlayKey(ev KeyEvent) {
	o := a.overlay
	if o.models != nil {
		a.modelKey(ev)
		return
	}
	page := max(1, o.height-1)
	if by := ev.scroll(page); by != 0 {
		o.top = max(0, o.top+by) // drawing it sets the other limit
		return
	}
	switch {
	case ev.Name == "escape", ev.is("q"), ev.is("?"):
		a.overlay = nil
	case ev.is(" "):
		o.top += page
	case ev.is("r") && a.overlayRequest() != nil:
		a.startReply(o.request)
	default:
		if req := a.overlayRequest(); req != nil {
			a.answerKey(ev, req)
		}
	}
}

func (a *TuiApp) modelKey(ev KeyEvent) {
	p := a.overlay.models
	list := p.choices(a.state.Provider)
	switch ev.Name {
	case "escape":
		a.overlay = nil
	case "up":
		p.at = max(0, p.at-1)
	case "down":
		p.at = min(p.at+1, len(list)-1)
	case "pageup":
		p.at = max(0, p.at-10)
	case "pagedown":
		p.at = min(p.at+10, len(list)-1)
	case "enter":
		if p.at >= 0 && p.at < len(list) {
			a.overlay = nil
			if m := list[p.at]; m.ready {
				a.switchModel(m.provider, m.model)
			} else {
				a.setHint(fmt.Sprintf("No key for %s. Run `albiagent keys set %s` or use --web.", m.provider, m.provider))
			}
		}
	default:
		if editField(&p.filter, ev) {
			p.at = 0
		}
	}
}
