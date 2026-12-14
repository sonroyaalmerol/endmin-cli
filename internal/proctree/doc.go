// Package proctree starts child processes in their own process group or job so
// a timeout, a cancellation or a shutdown can tear down the whole tree instead
// of leaving orphaned grandchildren behind.
package proctree
