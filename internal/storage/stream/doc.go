// Package stream keeps append-only byte streams with a record of metadata each:
// new bytes wait in the state database until enough of them make a segment record.
package stream
