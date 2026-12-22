package launcher

// rawInput can't be read for another process's console. Tests replace it.
var rawInput = func(int) (raw, known bool) { return false, false }
