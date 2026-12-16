// Package rfc reads the RFC series as the RFC Editor publishes it: the index
// of every RFC, the text of each one and the errata reported against them. It
// does the reading a model would otherwise do: it takes the page breaks out of
// a text, finds its sections, the requirements stated in BCP 14 words and its
// ABNF rules, and says which RFC replaced an obsolete one.
package rfc
