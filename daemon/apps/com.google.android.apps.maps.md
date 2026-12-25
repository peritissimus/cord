# Google Maps
Tested December 2026, Android 13.

- Find a place: `a.open("https://www.google.com/maps/search/?api=1&query=Gateway+of+India+Mumbai")`. Then `a.waitFor("stars (")`.
- The place sheet has separate labels for name, rating with the number of ratings, category and opening state.
- `Directions` also matches the screen before the place loads. Wait for the rating instead.
- A promotion such as `Maps is now faster` can cover the sheet. Tap `Close`, not `Manage`.
- Searches for a category, such as coffee shops, are not confirmed.
