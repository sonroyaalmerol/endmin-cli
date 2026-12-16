// Package design lets a model make logos and other vector drawings that hold
// up. The model describes geometry on a grid with a palette, never raw SVG:
// the package checks it, writes the SVG with exact arcs and outlined text, and
// shows the model what it drew at the sizes and on the surfaces it will be
// used at, with what a careful designer would send back.
//
// Advice alone does not make models look at their work or try a second idea,
// so exporting checks both: only a design that was shown as it is can be
// exported, and the first export is sent back once when it was the only idea.
//
// An SVG made elsewhere can be checked and cleaned the same way.
package design
