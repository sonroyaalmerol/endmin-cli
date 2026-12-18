### Start with the component library

This is new UI or a redesign, so the component library comes first. Do not start with a page, a layout or a "quick version" of the app and extract components later: that never happens, and the result is inconsistent.

1. First the theme: tokens for color in light and dark, type, spacing, radius, shadow and motion.
2. Then the components, in at most {{.ComponentGroups}} groups, each one step of the plan, foundations first: layout, typography and icons; then actions and form controls; then data display; then feedback and overlays; then navigation; then the composite ones.
3. Put them all on one gallery page, with their variants and states, and go through it with the browser in screenshots before any real page is started.
4. Only then the pages, put together from those components.

Account for **every** component listed here by its name. Each is either built in a named step, provided by a library or component that exists (say which), or not needed, with a reason particular to this project. "Out of scope", "can be added later" and "etc." are not reasons. When in doubt, build it. In a redesign, restyle the components that exist in place; do not make new ones beside them.
