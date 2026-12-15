// Package base holds the low-level primitives shared across endmin-cli:
// atomic files, file locks, path guards, ignore rules, IDs, error helpers, the
// pub/sub bus, scratch directories, the network guard and the workflow
// database.
//
// Its process helpers start child processes in their own process group or job so
// a timeout, a cancellation or a shutdown can tear down the whole tree instead
// of leaving orphaned grandchildren behind.
package base
