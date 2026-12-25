# X
Tested December 2026, Android 13.

- Profile: `a.open("https://x.com/HANDLE")`. Then `a.waitFor("Joined")`.
- The user's own profile: tap `Show navigation drawer`, then `Profile` with `{exact:true, index:0}`.
- The total number of posts appears in the header only after one `a.swipe("up")`.
- Read posts with `a.collect({pages:12})`. A post reads as name, `@handle`, `· 2d` or `· 13 Dec`, text, then the action buttons. Quoted posts have their own handle and date, so check whose they are. `Who to follow` appears in the middle of the list.
- The Posts tab shows posts and quotes. Replies have a separate tab.
- Never tap `Like`, `Repost`, `Follow` or `Post` without approval.
