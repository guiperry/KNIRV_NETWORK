// your_model.go — the "Your Model" panel above Controller & CLI (plan S-3 section 6.1).
//
// The panel shows the private model's state and offers Start, Stop, Train now, and
// the Chat / Lessons / Studio buttons. It talks to the model daemon only through
// ModelController. No daemon client is in the tree yet, so the default is unwired:
// every read reports "not connected" and every action says so. Nothing is simulated.
package ui

import (
	"context"
	"errors"
	"strconv"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// ModelStatus is what the panel shows. Zero values mean "unknown", not "zero".
type ModelStatus struct {
	Connected       bool   // the model daemon answered
	Profile         string // active profile name
	Running         bool
	Location        string // "This machine" or "External: data leaves your machine"
	LastTraining    string // last training result, as the daemon words it
	VerifiedLessons int    // lessons that passed verification
	LessonsNeeded   int    // lessons the next gate needs
}

// ModelController is the seam between the panel and the model daemon.
type ModelController interface {
	Status(ctx context.Context) (ModelStatus, error)
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	TrainNow(ctx context.Context) error
}

// errModelUnwired is returned by the default controller until the daemon client lands.
var errModelUnwired = errors.New("model daemon is not connected yet")

// unwiredModel is the default ModelController. It never reports success.
type unwiredModel struct{}

func (unwiredModel) Status(context.Context) (ModelStatus, error) {
	return ModelStatus{}, errModelUnwired
}
func (unwiredModel) Start(context.Context) error    { return errModelUnwired }
func (unwiredModel) Stop(context.Context) error     { return errModelUnwired }
func (unwiredModel) TrainNow(context.Context) error { return errModelUnwired }

// modelPanel holds the widgets that refresh() and render() update.
type modelPanel struct {
	gs  *guiState
	ctl ModelController

	profile  *canvas.Text
	state    *canvas.Text
	lessons  *canvas.Text
	location *widget.Label
	training *widget.Label
	note     *widget.Label
}

// buildModelPanel returns the "Your Model" panel. It is placed above Controller & CLI.
func (gs *guiState) buildModelPanel() fyne.CanvasObject {
	ctl := gs.modelCtl
	if ctl == nil {
		ctl = unwiredModel{}
	}
	mp := &modelPanel{gs: gs, ctl: ctl}

	title := canvas.NewText("YOUR MODEL", colMuted)
	title.TextSize = 10
	title.TextStyle = fyne.TextStyle{Bold: true}

	var profileTile, stateTile, lessonsTile fyne.CanvasObject
	profileTile, mp.profile = makeMetricTileRef("ACTIVE PROFILE", "Checking…")
	stateTile, mp.state = makeMetricTileRef("STATUS", "Checking…")
	lessonsTile, mp.lessons = makeMetricTileRef("VERIFIED LESSONS", "—")

	mp.location = widget.NewLabel("")
	mp.location.Wrapping = fyne.TextWrapWord
	mp.training = widget.NewLabel("")
	mp.training.Wrapping = fyne.TextWrapWord
	mp.note = widget.NewLabel("")
	mp.note.Wrapping = fyne.TextWrapWord

	startBtn := widget.NewButton("Start model", func() { mp.act("Start model", ctl.Start) })
	stopBtn := widget.NewButton("Stop model", func() { mp.act("Stop model", ctl.Stop) })
	trainBtn := widget.NewButton("Train now", func() { mp.act("Train now", ctl.TrainNow) })

	// Chat and Lessons need the local MyChatBrain front door, which is not wired yet.
	chatBtn := widget.NewButton("Chat", nil)
	chatBtn.Disable()
	lessonsBtn := widget.NewButton("Lessons", nil)
	lessonsBtn.Disable()
	studioBtn := widget.NewButton("Studio", gs.openCommandCenter)

	mp.refresh()

	return container.NewVBox(
		container.NewPadded(title),
		container.NewGridWithColumns(3, profileTile, stateTile, lessonsTile),
		container.NewPadded(container.NewVBox(mp.location, mp.training)),
		container.NewGridWithColumns(3, startBtn, stopBtn, trainBtn),
		container.NewGridWithColumns(3, chatBtn, lessonsBtn, studioBtn),
		container.NewPadded(mp.note),
		widget.NewSeparator(),
	)
}

// refresh reads the daemon status off the UI thread and renders it.
func (mp *modelPanel) refresh() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st, err := mp.ctl.Status(ctx)
		fyne.Do(func() { mp.render(st, err) })
	}()
}

// render shows a status. An error means the daemon is not reachable, and the panel says so.
func (mp *modelPanel) render(st ModelStatus, err error) {
	if err != nil || !st.Connected {
		setModelText(mp.profile, "—")
		setModelText(mp.state, "Not connected")
		setModelText(mp.lessons, "—")
		mp.location.SetText("")
		mp.training.SetText("")
		if err != nil {
			mp.note.SetText("Model status unavailable: " + err.Error())
		}
		return
	}
	setModelText(mp.profile, st.Profile)
	if st.Running {
		setModelText(mp.state, "Running")
	} else {
		setModelText(mp.state, "Stopped")
	}
	setModelText(mp.lessons, lessonsLine(st.VerifiedLessons, st.LessonsNeeded))
	mp.location.SetText("Runs on: " + st.Location)
	if st.LastTraining == "" {
		mp.training.SetText("Last training: none yet")
	} else {
		mp.training.SetText("Last training: " + st.LastTraining)
	}
	mp.note.SetText("")
}

// act runs one daemon action off the UI thread, reports the outcome, then refreshes.
func (mp *modelPanel) act(label string, fn func(context.Context) error) {
	mp.note.SetText(label + "…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := fn(ctx)
		fyne.Do(func() {
			if err != nil {
				mp.note.SetText(label + " failed: " + err.Error())
				return
			}
			mp.note.SetText(label + " requested.")
		})
		mp.refresh()
	}()
}

func setModelText(t *canvas.Text, s string) {
	t.Text = s
	t.Refresh()
}

// lessonsLine reads "N of M verified" and never claims a number it does not have.
func lessonsLine(verified, needed int) string {
	if needed <= 0 {
		return strconv.Itoa(verified) + " verified"
	}
	return strconv.Itoa(verified) + " of " + strconv.Itoa(needed) + " needed"
}
