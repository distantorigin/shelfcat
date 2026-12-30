# Connect servers and friends

Connect Shelfcat to your Audiobookshelf server and your friends, then choose what you share.

## Connect your Audiobookshelf server

If you don't have a server, skip this section. You can still search friends' books and download them.

You need to be an admin of the Audiobookshelf server, because only admins can make API keys. An API key works like a password that lets Shelfcat use your server.

### Make an API key

1. In Audiobookshelf, go to **Settings > API Keys**.
2. Select **Add API Key**.
3. Enter a name, such as `Shelfcat`.
4. Leave **Expires in (seconds)** empty, so that the key keeps working.
5. Under **Act on behalf of user**, select a user. Friends can find and download everything that user can see. To hold some books back, [make a separate user first](#limit-what-you-share).
6. Make sure **Enable** is on, and create the key.
7. Copy the key right away. Audiobookshelf only shows it once.

### Give Shelfcat the key

1. In Shelfcat, go to **Settings** and select the **Audiobookshelf** tab.
2. Enter your server's [address](#find-the-address-to-enter).
3. Paste the key.
4. Select **Connect**.

Shelfcat then says it's connected. A large library can take a few minutes to show up for friends.

### Find the address to enter

Enter an address that works from the computer running Shelfcat. That computer may not be the one your browser is on.

| Where Audiobookshelf is | Address |
| --- | --- |
| Same computer as Shelfcat | `http://localhost:13378` |
| Same computer, with Shelfcat in Docker | `http://host.docker.internal:13378` |
| Another computer or NAS on your network | That machine's address, such as `http://192.168.1.30:13378` |
| Behind your own domain | The domain, such as `https://books.example.com` |
| Another network, through Tailscale | Its Tailscale address, such as `http://100.101.102.103:13378` |

- **Port:** Audiobookshelf normally uses port 13378. If yours uses a different one, enter that instead.
- **Path:** If you open Audiobookshelf at a path such as `/audiobookshelf`, include the path but nothing after it.
- **HTTPS:** If your browser changes the address from `http://` to `https://`, enter the `https://` one.
- **Tailscale:** To use a Tailscale address, install Tailscale on the computer running Shelfcat. With Docker, install it on the server itself. Shelfcat's own **Connect to Tailscale** setting isn't enough, because it only lets your devices reach Shelfcat.

> [!WARNING]
> If Shelfcat reaches your server over the internet, use an `https://` address or Tailscale. With plain `http://`, other people could read your API key.

## Connect a friend

Both of you need Shelfcat, and it has to be running on both computers. Only one of you makes a code. Friends don't need accounts on each other's Audiobookshelf servers.

### Invite someone

1. In Shelfcat, go to **Friends**.
2. Under **Invite a friend**, enter a name for them. Only you see it.
3. Select **Make invite code**.
4. Send them the code privately. The first person to use it becomes your friend in Shelfcat.

A code works once and expires after a day.

### Accept an invite

1. In your own Shelfcat, go to **Friends**.
2. Under **Enter a code you were sent**, paste the whole code. It starts with `shelfcat:`.
3. Enter a name for your friend. Only you see it.
4. Select **Connect**.

The **Friends** page lists your friends in a table, which keeps itself up to date.

| Column | What it shows |
| --- | --- |
| **Books** | How many you can get from them. "Search only" means they have [closed stacks](#let-people-search-but-not-browse), so you don't see how many. **Indirect** ones come through them, from [friends of friends and beyond](#share-with-friends-of-friends) |
| **Down** and **Up** | How fast things are coming from them and going to them right now |
| **Total down** and **Total up** | How much you've received from them and sent them so far, including books that were passed along |
| **Last seen** | When they were last online |

To disconnect from a friend later, select **Remove** in their row, then confirm. That cuts them off immediately, including any downloads in progress.

## Get a book

1. Go to **Search** and enter a title, author, narrator, or series. To leave out books that are already on your server, select **Only show books I don't have**. Otherwise, those say "already in your library".
2. Choose what to do with the book:
   - **Play** opens a page where you can [listen in your browser](listen.md#listen-in-your-browser).
   - **Add to my library** copies it to your Audiobookshelf server. This button appears once you've connected a server.
   - **Download** saves it through your browser. A book with several files arrives as a zip.

You can follow added books under **Transfers**, which updates by itself. If your friend goes offline or you restart Shelfcat, it tries again by itself. If a transfer fails, select **Try again**.

To add books without having to ask, go to **Settings** and select the **Audiobookshelf** tab. Under **Automatically add to library after a user listens for**, choose a time. The time is counted for each person and book, and adds up over several days. It works on the page and in apps, whether you stream or play a downloaded copy. Shelfcat only does this once for each person, so a book you delete later doesn't come back. Podcasts aren't included, because adding one copies every episode.

If you have several book or podcast libraries, use **Add books to** and **Add podcasts to** on the same tab to choose where added ones go.

Shelfcat can only search friends who also run Shelfcat. An account on someone's Audiobookshelf server isn't enough.

## Limit what you share

Friends can find and download everything that the API key's user can see. To share only some libraries:

1. In Audiobookshelf, add a user who has access to only those libraries.
2. Give that user permission to download.
3. If you want to add friends' books to your library, give the user permission to upload too.
4. [Make an API key](#make-an-api-key) for that user.
5. In Shelfcat, go to **Settings**, paste the new key on the **Audiobookshelf** tab, and select **Connect**. Until you do, Shelfcat keeps using the old key.

## Let people search but not browse

By default, friends can see all the books you share. Their apps list them alongside their own. To only let people find your books by searching, turn on closed stacks:

1. In **Settings**, select the **Privacy** tab.
2. Select **Let people search my books, but not browse them (closed stacks)**.

People can still play and download what they find. Each search shows at most 20 of your books. Someone patient could still work out much of your list by searching many times, and friends may keep a list they already have until their Shelfcat next checks yours.

## Share with friends of friends

Books can travel from friend to friend. In **Settings**, on the **Privacy** tab, you can choose whether to see books from people beyond your own friends, and whether to share yours with them.

| Setting | Default | What it does |
| --- | --- | --- |
| **See books from people beyond my friends** | On | You can find, browse, and play books from your friends' friends, their friends, and so on, if they chose to share that way |
| **Share my books with people beyond my friends** | Off | Anyone connected to you through friends, however many steps away, can find and download the books you share, even though you never invited them |

> [!IMPORTANT]
> You can't see who your books reach. If you'd rather only share with people you invited, leave **Share my books with people beyond my friends** off.

Each friend in between passes books along, so the people at each end don't learn who the other is. While **See books from people beyond my friends** is on, your Shelfcat does this for others too. That uses some of your internet connection, but doesn't share your own books.

- **Distance:** Books travel up to 20 steps. Everyone in between has to be online, with Shelfcat running, for a book to play.
- **Speed:** A book is only as fast as the slowest connection along the way. If several people have it, Shelfcat uses the nearest one that's online. To skip the friends in between, see [Connect directly](#connect-directly).
- **Delay:** Books from far away can take several minutes to show up, or to disappear after someone goes offline.
- **Versions:** Friends with an older version of Shelfcat only pass along searches, and only one step.

### Connect directly

Books from far away can come straight from whoever has them, instead of through every friend in between. This is off by default, because you and the other person would see each other's IP addresses. It only happens if you've both turned it on.

1. In **Settings**, on the **Privacy** tab, select **Connect directly to people beyond my friends**.
2. Make sure that **Hide my IP address from friends** isn't selected. While it is, direct connections stay off.

A book starts playing the usual way, and switches over once there's a direct connection. If one can't be made, the book keeps coming through your friends. Before you turn this on, read [what others can see](privacy.md#what-others-can-see).
