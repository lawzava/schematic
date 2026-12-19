//go:build race

package code_test

// raceEnabled relaxes the timing assertion: the race detector slows the
// interpreter and the compiler by an order of magnitude.
const raceEnabled = true
