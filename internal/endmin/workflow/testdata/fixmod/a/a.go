package a

import (
	"fixmod/b"
)

type I interface {
	Apply() int
}

type Alpha struct{ Count int }

func (Alpha) Apply() int { return 1 }

type Beta struct{}

func (Beta) Apply() int { return 2 }

func Run(n int) int {
	return helper(n) + b.Scale(n)
}

func helper(n int) int { return n + 1 }

func UsePaths() int {
	var i I = Alpha{}
	total := i.Apply()
	total += Alpha{}.Apply()
	total += Beta{}.Apply()
	return total
}

const Limit = 3

var ErrX = 1
