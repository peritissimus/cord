# 2048 (Privacy Friendly)
Tested December 2026, version 1.4.2.

- The first screen has `START NEW GAME` and `CONTINUE GAME`. A new game replaces the saved one, so continue unless asked.
- Move with `a.flick("left")`. A plain `swipe` slows to a stop and the game ignores it.
- The 16 empty buttons without labels give the grid. Tiles are buttons with number labels at the same centres.
- Tiles slide for a moment after a move. Read until the board matches the expected one before the next move.
- In landscape, centre the flick on the board: `a.flick("up", {x, y})`.
