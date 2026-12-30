# Shelfcat

Shelfcat joins your [Audiobookshelf](https://www.audiobookshelf.org/) server with your friends' servers, so that you can search, play, and copy audiobooks from all of them in one place. Everyone runs their own copy of Shelfcat. There's no central server, and nothing to sign up for.

With Shelfcat, you can:

- Search all your friends' libraries at once. A book that several friends have shows up once.
- Listen to your friends' books in your browser or in the Audiobookshelf app.
- Add a friend's book to your own Audiobookshelf server, or download its files.
- Choose what you share, and whether people beyond your friends can find it.

It runs on Windows, Mac, Linux, and Docker. To set it up, [get started](#get-started).

> [!IMPORTANT]
> Shelfcat is new, so only invite people you trust. To connect people's computers, it uses [tailcat](https://github.com/tailscale/tailcat), which its authors at Tailscale, a networking company, call experimental. Shelfcat's tests pass on Windows, Mac, and Linux, but most real use has been on Windows. Nobody has yet tried the Mac app on a real Mac, or the Docker example on a real Docker server.

## How Shelfcat works

Audiobookshelf keeps your audiobooks on a server of your own. Shelfcat is a separate program that connects that server to your friends:

- **Your Audiobookshelf server** holds your books. Shelfcat reads them with an API key that you give it, which works like a password. You don't need to change the server or open it to the internet.
- **Your Shelfcat** runs on a computer that's usually on. It answers your friends' searches, sends them the books they choose, and gives you a page where you can do the same with theirs.
- **Each friend's Shelfcat** does the same for them.

Your friends' copies of Shelfcat only talk to your Shelfcat, never to your Audiobookshelf server. Friends don't get an account on your server, and they never see your API key.

### How friends connect

To add a friend, you make an invite code and send it to them. The code says how to reach your Shelfcat, and holds a key that works once. When your friend enters the code, your two copies of Shelfcat swap permanent keys. From then on, they recognize each other and connect by themselves whenever both are running.

Everything between you is encrypted. The two computers find each other through a relay, which is a public server that Tailscale runs. Then they connect directly, if your networks allow it. If they can't, the relay passes the traffic along. That's slower, but the relay can't read it. You don't need a Tailscale account, and you don't need to forward ports, which would open your network to connections from the internet.

### What happens when you search

1. Your Shelfcat sends your search to all your friends who are online, at the same time.
2. Each friend's Shelfcat looks through the books that friend shares. It also passes the search to their other friends, who answer if they've chosen to share that way.
3. The results come back to your Shelfcat. It adds matches from your own server, and from lists of books that your friends have already sent it.
4. Your Shelfcat combines copies of the same book, and shows you one list. It doesn't say who has each book.

### What happens when you choose a book

Searching doesn't copy anything. A book only leaves your friend's server when you do one of these:

- **Play** streams it. The parts you listen to come from your friend's server, through their Shelfcat and yours, to your browser or app. Your friend has to stay online, and nothing is added to your server.
- **Add to my library** copies the whole book to your Audiobookshelf server. After that, it's yours, and it plays even when your friend is offline. If your friend disconnects partway, Shelfcat tries again later, from another friend if one has the same recording. It tells recordings apart by their length, so an abridged one isn't mixed with the whole book.
- **Download** saves the book's files through your browser, without adding them to your server.

### How books travel further than your friends

Your friends have friends too. If someone further away chooses to share beyond their friends, their books can reach you through the people in between. Each copy of Shelfcat along the way only knows its own friends, so you don't learn whose book it is, and they don't learn who asked.

A search only goes as far as your friends' friends. For books from further away, each Shelfcat sends its friends a list of what they can get through it. Your Shelfcat searches those lists too.

You see these books by default, but yours stay with your friends unless you decide otherwise. See [Share with friends of friends](#share-with-friends-of-friends).

### How the app fits in

Shelfcat can also act as an Audiobookshelf server for phone apps. The app connects to your Shelfcat, which shows it your books and your friends' books as one library. Shelfcat remembers your place in each book. You can make logins for other people in your home, who then only need the app. See [Listen in the Audiobookshelf app](docs/listen.md).

## Get started

What you need depends on what you want to do:

| What you want to do | Shelfcat | Audiobookshelf server |
| --- | --- | --- |
| Share your books | Needed | Needed |
| Search, play, and download friends' books | Needed | Not needed |
| Add friends' books to your library | Needed | Needed |
| Listen in the app with a login from a friend | Not needed | Not needed |

Shelfcat, your Audiobookshelf server, and the device you listen on can all be different machines. For example, Audiobookshelf can stay on your network storage (NAS) while Shelfcat runs on your desktop computer and you listen on your phone. The computer running Shelfcat has to be on, and it has to be able to reach your Audiobookshelf server.

To set up Shelfcat:

1. [Install Shelfcat](docs/install.md) on a desktop computer or a server. You use it through a page in your browser. On a desktop computer, the page opens at <http://localhost:13390>.
2. Choose a username and password for the page. They don't have to match your Audiobookshelf login.
3. [Connect your Audiobookshelf server](#connect-your-audiobookshelf-server). If you don't have one, skip this step.
4. [Connect a friend](#connect-a-friend) with an invite code.
5. [Get a book](#get-a-book).

To listen on your phone, see [Listen in the Audiobookshelf app](docs/listen.md).

## Connect your Audiobookshelf server

If you don't have a server, skip this section. You can still search, play, and download friends' books.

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

Both of you need Shelfcat, and it has to be running on both computers. You don't need accounts on each other's Audiobookshelf servers, and having one isn't enough. Only one of you makes a code.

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

### Check on your friends

The **Friends** page lists your friends in a table, which keeps itself up to date.

| Column | What it shows |
| --- | --- |
| **Books** | How many you can get from them. "Search only" means they have [closed stacks](#let-people-search-but-not-browse), so you don't see how many. **Indirect** ones come through them, from [friends of friends and beyond](#share-with-friends-of-friends) |
| **Down** and **Up** | How fast things are coming from them and going to them right now |
| **Total down** and **Total up** | How much you've received from them and sent them so far, including books that were passed along |
| **Last seen** | When they were last online |

### Remove a friend

On the **Friends** page, select **Remove** in your friend's row, then confirm. That cuts them off immediately, including any downloads in progress. If you [share with people beyond your friends](#share-with-friends-of-friends), they may still find your books through a friend you both have.

## Get a book

1. Go to **Search** and enter a title, author, narrator, or series. To leave out books that are already on your server, select **Only show books I don't have**. Otherwise, those say "already in your library".
2. Choose what to do with the book:
   - **Play** opens a page where you can [listen in your browser](docs/listen.md#listen-in-your-browser).
   - **Add to my library** copies it to your Audiobookshelf server. This button appears once you've connected a server.
   - **Download** saves it through your browser. A book with several files arrives as a zip.

You can follow added books under **Transfers**, which updates by itself. If your friend or your Audiobookshelf server goes offline, or you restart Shelfcat, it tries again by itself. If a transfer fails, select **Try again**.

Shelfcat keeps each book on its own computer until all of it has arrived, and then sends it to Audiobookshelf. The disk that holds [Shelfcat's files](docs/reference.md#files) needs enough free space for that. Shelfcat fetches two books at a time, and keeps what has arrived of any that are waiting to carry on. If you have a book already and add one that somebody else reads, it gets a folder of its own.

To add books without having to ask, go to **Settings** and select the **Audiobookshelf** tab. Under **Automatically add to library after a user listens for**, choose a time. The time is counted for each person and book, and adds up over several days. It works on the page and in apps, whether you stream or play a downloaded copy. Shelfcat only does this once for each person, so a book you delete later doesn't come back. Podcasts aren't included, because adding one copies every episode.

If you have several book or podcast libraries, use **Add books to** and **Add podcasts to** on the same tab to choose where added ones go.

## Choose what you share

Friends can find and download the books you share. So can anyone a friend gives an [app login](docs/listen.md#let-someone-else-listen) to. Nobody else can, unless you decide otherwise.

### Limit what you share

Friends can find and download everything that the API key's user can see. To share only some libraries:

1. In Audiobookshelf, add a user who has access to only those libraries.
2. Give that user permission to download.
3. If you want to add friends' books to your library, give the user permission to upload too. To add new episodes to podcasts you have, they also need permission to update.
4. [Make an API key](#make-an-api-key) for that user.
5. In Shelfcat, go to **Settings**, paste the new key on the **Audiobookshelf** tab, and select **Connect**. Until you do, Shelfcat keeps using the old key.

### Let people search but not browse

By default, friends can see all the books you share. Their apps list them alongside their own. To only let people find your books by searching, turn on closed stacks:

1. In **Settings**, select the **Privacy** tab.
2. Select **Let people search my books, but not browse them (closed stacks)**.

People can still play and download what they find. Each search shows at most 20 of your books. Someone patient could still work out much of your list by searching many times, and friends may keep a list they already have until their Shelfcat next checks yours.

If you also [share with people beyond your friends](#share-with-friends-of-friends), only your friends' friends can find your books this way. People further away can't, because they only see lists.

### Share with friends of friends

In **Settings**, on the **Privacy** tab, you can choose whether to see books from [people beyond your own friends](#how-books-travel-further-than-your-friends), and whether to share yours with them.

| Setting | Default | What it does |
| --- | --- | --- |
| **See books from people beyond my friends** | On | You can find, browse, and play books from your friends' friends, their friends, and so on, if they chose to share that way |
| **Share my books with people beyond my friends** | Off | Anyone connected to you through friends, however many steps away, can find and download the books you share, even though you never invited them |

> [!IMPORTANT]
> You can't see who your books reach. If you'd rather only share with people you invited, leave **Share my books with people beyond my friends** off.

While **See books from people beyond my friends** is on, your Shelfcat also passes other people's books along between your friends. That uses some of your internet connection, but doesn't share your own books.

- **Distance:** Books travel up to 20 steps, where each step is from one friend to the next. Everyone in between has to be online, with Shelfcat running, for a book to play.
- **Speed:** A book is only as fast as the slowest connection along the way. If several people have it, Shelfcat uses the nearest one that's online. To skip the friends in between, see [Connect directly](#connect-directly).
- **Delay:** Books from far away can take several minutes to show up. After someone goes offline or stops sharing, their books can stay listed for up to an hour, but they won't play.

### Connect directly

You and your friends already connect directly when your networks allow it. This setting is about people beyond your friends. With it on, their books can come straight to you, instead of through every friend in between.

It's off by default, because you and the other person would see each other's IP addresses. It only happens if you've both turned it on.

1. In **Settings**, on the **Privacy** tab, select **Connect directly to people beyond my friends**.
2. Make sure that **Hide my IP address from friends** isn't selected. While it is, direct connections stay off.

A book starts playing the usual way, and switches over once there's a direct connection. If one can't be made, the book keeps coming through your friends. Before you turn this on, read [what others can see](#what-others-can-see).

## Privacy and security

### What Shelfcat protects

- **Connections:** Traffic between you and each friend is encrypted. Relays can't read it.
- **Who can connect:** Only friends can connect to your Shelfcat, unless you've turned on both sharing beyond your friends and [direct connections](#connect-directly). Each invite code works once and expires after a day.
- **What friends can do:** They can search, browse, play, and download the books you share. They never see your API key.
- **Shelfcat's page:** It needs your username and password. Other devices can only open it if you run Shelfcat on a server or connect it to Tailscale. On your own network, the page and the connection to apps aren't encrypted, so don't open their ports to the internet.
- **Names:** Search results don't say who has a book, and the names you give friends stay on your computer.

### What others can see

- **Your IP address:** Friends can see it, unless you select **Hide my IP address from friends** in **Settings**, on the **Privacy** tab, and [restart Shelfcat](docs/install.md#start-and-stop-shelfcat). Everything then goes through relays, which is slower. The relay can always see your address.
- **Your searches:** A friend's computer receives your searches and knows they came from you. Shelfcat doesn't record them, but someone could change their copy so that it does.
- **Friends of friends:** While **See books from people beyond my friends** is on, which is the default, your searches also reach your friends' friends, if they share that way. They can tell which friend passed a search along, but not that you sent it. Searches don't go further than that.
- **People beyond your friends:** If you turn on **Share my books with people beyond my friends**, people you don't know can see the titles you share and download the books. They can't tell whose they are, only roughly how many friends away.
- **Your list of books:** Friends can see a list of the books you share, unless you [only let people search](#let-people-search-but-not-browse).
- **People your friends let in:** A friend can make app logins for other people, who can then find and download your books too. Your Shelfcat can't tell them apart from your friend.
- **Books passed along:** When a book comes through friends, each of them could read or change it, because it's only encrypted between one friend and the next. Shelfcat just passes it on, but someone could change their copy. They could also interfere when a direct connection is set up, to learn either person's IP address or send a different file.
- **Direct connections:** If you turn on **Connect directly to people beyond my friends**, people you don't know can see your IP address when a book goes between you. If you also share your books with them, anyone who can find those books could get your address on purpose. They don't get your name, but someone who already knows your address could recognize it. This is off by default.
- **Listening statistics:** Whoever runs the Shelfcat you log in to can see how long you've listened.
- **What you play:** When you play a friend's book, their computer can see which parts of which files you fetch.
- **Who has a book:** Search results don't say, but someone determined could work it out.
- **Friends in common:** All your friends see the same Shelfcat address for you. Two of them comparing notes could tell that they both know you.
- **GitHub:** When it starts, and once a day, Shelfcat asks GitHub whether there's a new version. GitHub can see your IP address, but nothing about your books or friends. To turn this off, go to **Settings**, and on the **General** tab, clear **Tell me about new versions**.
- **Tailscale:** If you connect Shelfcat to it, Tailscale knows about that machine, like any other of yours. It can't read your traffic, and Shelfcat doesn't send it logs.

### Protect your keys

Keep `state.json` private. It holds your keys and your Audiobookshelf API key, and anyone who copies it can pretend to be you. If you connected Shelfcat to Tailscale, keep the `tailscale` folder next to it private too. To find them, see [Files](docs/reference.md#files).

## More guides

| Guide | What it covers |
| --- | --- |
| [Install Shelfcat](docs/install.md) | Windows, Mac, Linux, and servers, plus updating and removing |
| [Listen in the Audiobookshelf app](docs/listen.md) | Phones, logins for other people, and listening away from home |
| [Troubleshooting](docs/troubleshooting.md) | Fixes for common problems |
| [Reference](docs/reference.md) | Commands, options, ports, and files |

## Build from source

You need [Go](https://go.dev/dl/) 1.27.5 or later. Run these commands in the repository's folder:

| Command | What it does |
| --- | --- |
| `go run ./build` | Makes the program for your computer, in `bin` |
| `go run ./build check` | Checks the code and runs the tests |
| `go run ./build release` | Makes the downloads for every system, with checksums, in `dist` |

To include the Windows installer in the downloads, install [NSIS](https://nsis.sourceforge.io/) first.

[CHANGELOG.md](CHANGELOG.md) says what's new in each version.

If you want to change the code, start with [AGENTS.md](AGENTS.md). It says where things are and which rules to keep.

## License

Shelfcat is available under the [MIT License](LICENSE). The downloads include other people's software, with its licenses in `Third-party licenses.txt`.
