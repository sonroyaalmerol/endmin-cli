package tui

// cacheColdLabel is the footer marker for an expired prompt cache. Most
// providers keep the cache for a best-effort time, so the expiry is an
// estimate: the entry can be evicted sooner or outlive it.
const cacheColdLabel = "cache likely cold"
