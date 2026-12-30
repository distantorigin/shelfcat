# Shelfcat

Shelfcat lets you search, play, and download the audiobooks on your friends' [Audiobookshelf](https://www.audiobookshelf.org/) servers. Each of you runs your own copy of Shelfcat, and you connect to each other with an invite code.

With Shelfcat, you can:

- Search all your friends' libraries at once. A book that several friends have shows up once.
- Add a friend's book to your own Audiobookshelf server, or download its files.
- Listen to your friends' books in your browser or in the Audiobookshelf app.

Connections between friends are end-to-end encrypted. There's no central server that knows who has what, and you don't need to forward ports or sign up for anything.

> [!IMPORTANT]
> Shelfcat is new, so only invite people you trust. It uses [tailcat](https://github.com/tailscale/tailcat), Tailscale's tunnel software, which its authors call experimental. Most testing has been on Windows, with some on Linux. Nobody has yet tried the Mac app on a real Mac, or the Docker example on a real Docker server.

## How it works

```text
Audiobookshelf app --> your Shelfcat <== encrypted ==> friend's Shelfcat --> friend's Audiobookshelf
                            |
                            +--> your Audiobookshelf
```

When you search, your Shelfcat asks each friend's Shelfcat, which looks through that friend's server. Friends never connect to your Audiobookshelf server directly.

| What you want to do | Shelfcat | Audiobookshelf server |
| --- | --- | --- |
| Share your books | Needed | Needed |
| Search and download friends' books | Needed | Not needed |
| Listen in the app with a login from a friend | Not needed | Not needed |

Shelfcat, your Audiobookshelf server, and the device you listen on can all be different machines. For example, Audiobookshelf can stay on your network storage (NAS) while Shelfcat runs on your desktop computer and you listen on your phone. The computer running Shelfcat has to be on, and it has to be able to reach your Audiobookshelf server.

## Quick start

1. [Install Shelfcat](docs/install.md) on a desktop computer or a server. You use Shelfcat through a page in your browser. On a desktop computer, it opens at <http://localhost:13390>.
2. Choose a username and password for the page. They don't have to match your Audiobookshelf login.
3. Go to **Settings** and [connect your Audiobookshelf server](docs/connect.md#connect-your-audiobookshelf-server). If you don't have one, skip this step.
4. Go to **Friends**. Make an invite code and send it to a friend, or paste a code that a friend sent you.
5. Go to **Search** and look for a book.
6. Select **Play** to listen in your browser, or **Download** to save the book's files. If you connected a server, you can also select **Add to my library**.

To listen on your phone, see [Listen in the Audiobookshelf app](docs/listen.md).

## Guides

| Guide | What it covers |
| --- | --- |
| [Install Shelfcat](docs/install.md) | Windows, Mac, Linux, and servers, plus updating and removing |
| [Connect servers and friends](docs/connect.md) | API keys, which address to enter, invite codes, and what you share |
| [Listen in the Audiobookshelf app](docs/listen.md) | Phones, logins for other people, and listening away from home |
| [Privacy and security](docs/privacy.md) | What friends can and can't see |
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
