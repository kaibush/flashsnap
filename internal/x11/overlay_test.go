//go:build linux

package x11

import (
	"testing"

	"flashsnap/internal/platform"
)

func newTestOverlaySession() *overlaySession {
	s := &overlaySession{
		w:           1280,
		h:           720,
		localBounds: platform.Rect{X: 0, Y: 0, W: 1280, H: 720},
		opts: platform.SelectOptions{
			InitialMode:      "shot",
			AllowAnnotations: true,
		},
		mode:     "shot",
		state:    stateSelected,
		sel:      platform.Rect{X: 100, Y: 100, W: 400, H: 300},
		hoverBtn: -1,
		cursors:  &cursorSet{},
	}
	s.layoutToolbar()
	return s
}

func findToolbarButton(t *testing.T, s *overlaySession, kind tbBtnKind) tbButton {
	t.Helper()
	for _, b := range s.tbButtons {
		if b.kind == kind {
			return b
		}
	}
	t.Fatalf("toolbar button kind %v not found", kind)
	return tbButton{}
}

func TestOverlayUndoRedoHistoryAndToolbarState(t *testing.T) {
	s := newTestOverlaySession()

	// Initial state: both Undo and Redo disabled.
	if !findToolbarButton(t, s, btnUndo).disabled {
		t.Fatal("expected Undo disabled initially")
	}
	if !findToolbarButton(t, s, btnRedo).disabled {
		t.Fatal("expected Redo disabled initially")
	}
	if s.undoAnnotation() {
		t.Fatal("undo on empty history should return false")
	}
	if s.redoAnnotation() {
		t.Fatal("redo on empty history should return false")
	}

	a1 := annotation{kind: toolRect, x0: 110, y0: 110, x1: 200, y1: 180}
	a2 := annotation{kind: toolArrow, x0: 120, y0: 120, x1: 250, y1: 220}
	a3 := annotation{kind: toolMosaic, x0: 150, y0: 150, x1: 260, y1: 240}

	s.pushAnnotation(a1)
	s.pushAnnotation(a2)

	if len(s.annotations) != 2 || len(s.redoStack) != 0 {
		t.Fatalf("unexpected stack sizes after pushes: undo=%d redo=%d", len(s.annotations), len(s.redoStack))
	}
	if findToolbarButton(t, s, btnUndo).disabled {
		t.Fatal("expected Undo enabled after pushing annotations")
	}
	if !findToolbarButton(t, s, btnRedo).disabled {
		t.Fatal("expected Redo disabled before any undo")
	}

	// Undo once -> a2 moves to redoStack.
	if !s.undoAnnotation() {
		t.Fatal("first undo should succeed")
	}
	if len(s.annotations) != 1 || s.annotations[0].kind != toolRect {
		t.Fatalf("unexpected annotations after 1st undo: %+v", s.annotations)
	}
	if len(s.redoStack) != 1 || s.redoStack[0].kind != toolArrow {
		t.Fatalf("unexpected redoStack after 1st undo: %+v", s.redoStack)
	}
	if findToolbarButton(t, s, btnUndo).disabled || findToolbarButton(t, s, btnRedo).disabled {
		t.Fatal("expected both Undo and Redo enabled after 1st undo")
	}

	// Undo second -> annotations empty, Undo disabled, Redo enabled.
	if !s.undoAnnotation() {
		t.Fatal("second undo should succeed")
	}
	if len(s.annotations) != 0 || len(s.redoStack) != 2 {
		t.Fatalf("unexpected stacks after 2nd undo: undo=%d redo=%d", len(s.annotations), len(s.redoStack))
	}
	if !findToolbarButton(t, s, btnUndo).disabled {
		t.Fatal("expected Undo disabled when all annotations undone")
	}
	if findToolbarButton(t, s, btnRedo).disabled {
		t.Fatal("expected Redo enabled when redoStack non-empty")
	}

	// Redo restores in LIFO order: a1 then a2.
	if !s.redoAnnotation() {
		t.Fatal("first redo should succeed")
	}
	if len(s.annotations) != 1 || s.annotations[0].kind != toolRect {
		t.Fatalf("expected a1 restored first, got %+v", s.annotations)
	}
	if !s.redoAnnotation() {
		t.Fatal("second redo should succeed")
	}
	if len(s.annotations) != 2 || s.annotations[1].kind != toolArrow || len(s.redoStack) != 0 {
		t.Fatalf("expected a2 restored and redoStack empty, got undo=%+v redo=%+v", s.annotations, s.redoStack)
	}
	if !findToolbarButton(t, s, btnRedo).disabled {
		t.Fatal("expected Redo disabled once redoStack drained")
	}

	// Undo then draw a new annotation -> redoStack must clear.
	if !s.undoAnnotation() {
		t.Fatal("undo before branch failed")
	}
	s.pushAnnotation(a3)
	if len(s.annotations) != 2 || s.annotations[1].kind != toolMosaic {
		t.Fatalf("unexpected annotations after new branch: %+v", s.annotations)
	}
	if len(s.redoStack) != 0 {
		t.Fatalf("expected redoStack cleared on new annotation, got %d", len(s.redoStack))
	}
	if !findToolbarButton(t, s, btnRedo).disabled {
		t.Fatal("expected Redo disabled after branching")
	}
}

func TestOverlayToolbarUndoRedoClicksAndReset(t *testing.T) {
	s := newTestOverlaySession()
	s.pushAnnotation(annotation{kind: toolRect, x0: 110, y0: 110, x1: 200, y1: 180})

	undoBtn := findToolbarButton(t, s, btnUndo)
	if !s.onButtonPress(1, undoBtn.rect.X+undoBtn.rect.W/2, undoBtn.rect.Y+undoBtn.rect.H/2) {
		t.Fatal("clicking enabled Undo button should trigger redraw")
	}
	if len(s.annotations) != 0 || len(s.redoStack) != 1 {
		t.Fatalf("unexpected stacks after Undo click: undo=%d redo=%d", len(s.annotations), len(s.redoStack))
	}

	redoBtn := findToolbarButton(t, s, btnRedo)
	if !s.onButtonPress(1, redoBtn.rect.X+redoBtn.rect.W/2, redoBtn.rect.Y+redoBtn.rect.H/2) {
		t.Fatal("clicking enabled Redo button should trigger redraw")
	}
	if len(s.annotations) != 1 || len(s.redoStack) != 0 {
		t.Fatalf("unexpected stacks after Redo click: undo=%d redo=%d", len(s.annotations), len(s.redoStack))
	}

	// Undo then right-click to reset selection -> both stacks must clear.
	s.undoAnnotation()
	s.onButtonPress(3, 150, 150)
	if s.state != stateIdle {
		t.Fatalf("expected stateIdle after right-click reset, got %v", s.state)
	}
	if len(s.annotations) != 0 || len(s.redoStack) != 0 {
		t.Fatalf("expected both stacks cleared on reset: undo=%d redo=%d", len(s.annotations), len(s.redoStack))
	}
}
