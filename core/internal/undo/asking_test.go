package undo

import (
	"testing"
	"testing/synctest"
)

func TestACommandWaitsForTheOneBeforeItUnlessAQuestionIsOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewChangeLog(nil)
		if !c.BeginAsk() || c.Idle() {
			t.Fatal("the first command could not begin")
		}
		second := make(chan bool, 1)
		go func() { second <- c.BeginAsk() }()
		synctest.Wait()
		if len(second) != 0 {
			t.Fatal("the second command did not wait for the first")
		}
		c.EndAsk()
		if !<-second {
			t.Fatal("the second command was lost although no question was open")
		}
		go func() { second <- c.BeginAsk() }()
		synctest.Wait()
		c.AskOpen(func() {
			if <-second || c.BeginAsk() {
				t.Error("a command began while a question was open")
			}
		})
		c.EndAsk()
		if !c.Idle() {
			t.Error("not idle after the last command ended")
		}
	})
}
