# Listen in the Audiobookshelf app

Shelfcat can act as an Audiobookshelf server for phone and tablet apps. The app then shows your own books and your friends' books in one library.

To try a book without an app, you can [listen in your browser](#listen-in-your-browser).

## Before you start

- [Install Shelfcat](install.md), and connect it to your server or a friend.
- Install an app. For Android, get [Audiobookshelf from Google Play](https://play.google.com/store/apps/details?id=com.audiobookshelf.app). The iPhone version is [a beta that's often full](https://github.com/advplyr/audiobookshelf-app). [BookPlayer](https://apps.apple.com/app/bookplayer/id1138219998) also works on iPhone, but starts streamed books from the beginning, and doesn't count towards your listening statistics. Other Audiobookshelf apps, such as Lissen and ShelfPlayer, might work, but nobody has tested them with Shelfcat.

If a friend runs Shelfcat and gave you a login, you only need the app. See [Use a login from a friend](#use-a-login-from-a-friend).

## Connect the app

1. In Shelfcat, go to **Apps** and select **Let apps connect**. If your computer asks whether to allow Shelfcat, say yes.
2. Under **Name for a new login**, enter a name and select **Make login**.
3. Copy the password. Shelfcat only shows it once.
4. In the app, add a server. For its address, enter one from Shelfcat's **Apps** page, such as `http://192.168.1.20:13391`. If it lists several, use the first one that works.
5. Sign in with the login you made in step 2, not your Audiobookshelf login.

The app connects to the computer running Shelfcat, even if your Audiobookshelf server is on a different one. These ports are easy to mix up:

| Port | What it's for | Where you enter it |
| --- | --- | --- |
| 13378 | Your Audiobookshelf server | Shelfcat's **Settings** |
| 13390 | Shelfcat's page | Your browser |
| 13391 | Shelfcat's connection for apps | The Audiobookshelf app |

Only apps can use port 13391. You can't add Shelfcat to an Audiobookshelf server.

## What the app can do

The library has your own books and those of friends who are online. It also has books from [friends of friends, and beyond](../README.md#share-with-friends-of-friends), if they chose to share that way.

Your app shows these as separate libraries that you can switch between:

- **Everyone's books:** your own books and everyone else's.
- **From friends:** only the books that aren't on your Audiobookshelf server. You see this once you've connected your server and added a friend.

Podcasts have libraries of their own, if there are any.

When you play a friend's book, it streams from their computer through yours. It isn't added to your Audiobookshelf server.

You can browse, search, play, and download books to your phone. Bookmarks, podcasts, and ebooks work too.

The app can't do these things through Shelfcat:

- Add books to your Audiobookshelf server
- Use collections or playlists
- Convert files that your device can't play

## Listen in your browser

1. In Shelfcat, go to **Search** and look for a book or podcast.
2. Select **Play**. For a podcast, then choose an episode.
3. To jump to another place, select a chapter or part, or drag the player's slider.

When you play the same book again, it carries on where you stopped.

- **Your place:** It's saved in the browser you used, for the address you opened Shelfcat at. Other browsers and the app don't know about it. To have your place on all your devices, use the app.
- **File types:** Some browsers can't play some kinds of file, such as WMA.

## Listen away from home

The address in the previous steps works on your home network. To listen from anywhere, let Shelfcat join your [Tailscale](https://tailscale.com/) network. Your phone then reaches it over an encrypted connection, and nothing is open to the internet.

> [!WARNING]
> Don't forward Shelfcat's ports to the internet instead. Without Tailscale, the connection between the app and Shelfcat isn't encrypted, so other people could read your passwords.

You need a Tailscale account, which you can create in step 2. The computer running Shelfcat doesn't need the Tailscale app.

1. In Shelfcat, go to **Settings**, and on the **Tailscale** tab, select **Connect to Tailscale**.
2. Open the link that appears, and sign in to Tailscale.
3. Go back to Shelfcat and reload the page.
4. On your phone, install Tailscale and sign in with the same account. Leave it on while you listen.
5. In Shelfcat, go to **Apps**. If you haven't connected an app yet, turn on app connections and make a login.
6. In the app, add the address from the **Apps** page that ends in `.ts.net:13391`, and sign in.

You can also open Shelfcat's page from your other devices with Tailscale. **Settings** shows its address.

Shelfcat shows up in Tailscale as a machine called `shelfcat`. If you limit which devices can reach each other in Tailscale, those rules apply to it. Tailscale might ask you to sign in again after a few months, and **Settings** shows a new link when it does.

## Let someone else listen

You can make a login for someone who doesn't have Shelfcat or a server.

> [!IMPORTANT]
> Anyone with a login can reach every book you can, including your friends' books.

1. In Shelfcat, go to **Apps**. If you see **Let apps connect**, select it.
2. Under **Name for a new login**, enter a name and select **Make login**.
3. Copy the password. Shelfcat only shows it once.
4. If they aren't on your home network, [connect Shelfcat to Tailscale](#listen-away-from-home) if you haven't yet. Then open Tailscale's admin console and share the `shelfcat` machine with them.
5. Send them:
   - The address from the **Apps** page. Away from your network, they need the one that ends in `.ts.net:13391`
   - Their username and password
   - The link from Tailscale, if you shared the machine

## Use a login from a friend

You need the address, username, and password that your friend made for you. You don't need Shelfcat or a server.

1. Install an Audiobookshelf app. For Android, get [Audiobookshelf from Google Play](https://play.google.com/store/apps/details?id=com.audiobookshelf.app). The iPhone version is [a beta that's often full](https://github.com/advplyr/audiobookshelf-app).
2. If your friend sent you a Tailscale link, install Tailscale and sign in with your own account, or create one. Otherwise, go to step 4.
3. Open the link to accept it. Leave Tailscale on while you listen.
4. In the app, add a server with the address your friend sent.
5. Sign in with the username and password they gave you.

## See how much you've listened

Shelfcat counts listening time for each login, by day and by book, and keeps a list of the latest 300 times someone listened. You can see your own in the app's statistics. Shelfcat's **Apps** page shows the totals for every login.

Listening in the browser counts too. To add it to a login's statistics, give the login the same name you use to sign in to Shelfcat's page.

These statistics stay on the computer running Shelfcat. They aren't sent to your Audiobookshelf server or to friends.

## Keep your place

Shelfcat keeps a separate place in each book for each login, on the computer running it.

To keep the same place in Shelfcat and on your own Audiobookshelf server, give your login the same name as the Audiobookshelf user your API key belongs to. This works for books you own, but not for podcasts. Discarding a place in one discards it in the other as well.

If you start a friend's book and later add it to your library, you carry on where you were.
