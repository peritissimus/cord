# Google Play Store
Tested December 2026 on realme UI 4.0.

- Search: `a.open("market://search?q=vlc&c=apps")`. Then `a.waitFor("Install")`, and swipe up until the app name is on screen. In landscape the ad fills the first screen.
- An exact app name shows its details in the results: name with developer, `Install`, `Average rating 4.5 stars in 1 million reviews`, size. No tap is needed. Other results are one label with `Star rating: 4.6`.
- Do not use links to an app's page (`market://details` or `play.google.com/store/apps/details`). On this phone they open the maker's own store on the main screen, even from a hidden display.
- An ad for a different app is often first, after `Sponsored`, with its own `Install` and rating. Read only the labels that follow the name you want.
- Installing needs the user's approval.
