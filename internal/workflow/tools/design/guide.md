## Designing a logo or drawing

Use the {{tool "svg_design"}} tool for logos, icons and other vector drawings. Do not write SVG by hand and do not edit exported files: describe the design to the tool, which draws exact geometry, shows you the result and writes every file. For an SVG that is there already, use its `check` action.

How to get to something good:

1. **Find the idea first.** Write down in one line each what the name, the product and its first letter suggest, and pick forms that say one of those things. One idea per logo. Avoid what every product has: a plain letter in a rounded square, a random swoosh, a globe, a light bulb, a generic hexagon.
2. **Draw at least {{.WantedIdeas}} different ideas in one `draw` call**, different in concept and not only in color, and compare them side by side. Pick one, say why, and refine it over several `draw` calls.
3. **Build it from few simple shapes that share measures.** One or {{lit "two"}} stroke widths, one corner radius, positions on the grid's eighths, angles of {{lit "30, 45, 60 or 90"}} degrees. Let shapes touch, align or be clearly apart, never almost. Use `cut` for negative space, and `mirror` and `repeat` for symmetry instead of placing copies by eye.
4. **Judge the picture, not the description.** Look at the {{.SmallestIcon}} pixel version first: if you cannot tell what it is, take something away. Then check that it is balanced, that gaps are as wide as strokes or clearly wider, that it works in one color and on dark, and that the name belongs to the mark in weight and style.
5. **Change what the tool reports** or be able to say why it is right as it is.

Color: one strong color and one dark neutral are enough; add `dark` for dark surfaces. Type: search with `fonts`, choose a face whose weight and corners fit the mark, and set large type slightly tighter (`tracking` {{lit "-10 to -30"}}).
