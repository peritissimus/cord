# YouTube
Tested December 2026, Android 13.

- Search: `a.open("https://www.youtube.com/results?search_query=bairi+piya+devdas")`. Then `a.waitFor("views")`.
- Each result is one label: title, length, channel, views, age, `play video`. The length is there, so do not play the video to find it.
- A mini player from an earlier video can stay on screen, with its own time label. It matches words like `minutes`. Never read a length from `floaty_bar` or `watch_player`.
- Results can include paid films and ads. Several uploads can match a song, so report the title and channel with the length.
- Opening a link adds the search to the account's history.
