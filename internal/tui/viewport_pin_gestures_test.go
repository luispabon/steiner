package tui

import "testing"

func TestPinnedScrollGestures(t *testing.T) {
	for _, gesture := range []string{"wheel up", "drag auto-scroll up", "wheel down", "drag auto-scroll down"} {
		t.Run(gesture, func(t *testing.T) {
			f := newPinCase(t, "tool", 14)
			m := f.m
			line := pinFirstLine(t, f)
			m.autoScroll = false
			m.viewport.GotoBottom()
			m.autoScroll = true
			if !clickPinTarget(t, f, line) || !m.pin.active {
				t.Fatal("collapse did not create a pin")
			}
			padBefore := len(m.viewport.Lines()) - m.contentTopPad - len(m.bgFormat.lines)
			if padBefore <= 0 {
				t.Fatal("test setup has no bottom pad")
			}
			switch gesture {
			case "wheel up":
				m.scrollUp(1)
			case "drag auto-scroll up":
				m.mousePressX, m.mousePressY = 10, 1
				m.dragScrollDir, m.dragScrollTicking, m.dragScrollEpoch = -1, true, 1
				m.handleDragAutoScrollTick(dragAutoScrollTickMsg{epoch: 1})
			case "wheel down":
				m.scrollDown(1)
			case "drag auto-scroll down":
				m.mousePressX, m.mousePressY = 10, 1
				m.dragScrollDir, m.dragScrollTicking, m.dragScrollEpoch = 1, true, 1
				m.handleDragAutoScrollTick(dragAutoScrollTickMsg{epoch: 1})
			}
			if gesture == "wheel down" || gesture == "drag auto-scroll down" {
				if m.pin.active {
					t.Fatal("down gesture retained pin")
				}
				if gesture == "wheel down" && !m.autoScroll {
					t.Fatal("wheel down at bottom did not restore follow")
				}
			} else if m.pin.active {
				padAfter := len(m.viewport.Lines()) - m.contentTopPad - len(m.bgFormat.lines)
				if padAfter >= padBefore {
					t.Fatal("up gesture did not shrink bottom pad")
				}
			}
		})
	}
}
