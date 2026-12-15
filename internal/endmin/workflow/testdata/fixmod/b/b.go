package b

func Scale(n int) int { return n * 2 }

func Outer() int { return Scale(3) }

func Unused() int { return 0 }
