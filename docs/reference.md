# Reference

## Commands

You can do everything on Shelfcat's page, except reset a forgotten login. To use a terminal instead, run these commands:

| Command | What it does |
| --- | --- |
| `shelfcat` | Starts Shelfcat and opens its page |
| `shelfcat up` | Starts Shelfcat without opening a browser |
| `shelfcat stop` | Stops Shelfcat |
| `shelfcat version` | Shows which version you have. It's also in **Settings**, on the **General** tab |
| `shelfcat invite NAME` | Makes an invite code for a friend you'll call `NAME` |
| `shelfcat join CODE NAME` | Accepts an invite `CODE` from a friend you'll call `NAME` |
| `shelfcat friends` | Lists your friends and who's online |
| `shelfcat remove NAME` | Disconnects a friend, or cancels an unused invite |
| `shelfcat reset-login` | Forgets the page's username and password, so that you can choose new ones |

Names can have up to 32 lowercase letters, digits, and dashes.

In Docker, start each command with `docker compose exec shelfcat`. For example, run `docker compose exec shelfcat shelfcat friends`. To stop Shelfcat there, use `docker compose stop`.

If your terminal can't find `shelfcat`, use its full path:

| System | Full path |
| --- | --- |
| Windows PowerShell | `& "$env:LOCALAPPDATA\Programs\Shelfcat\shelfcat.exe"` |
| Mac | `/Applications/Shelfcat.app/Contents/MacOS/shelfcat` |
| Linux | `~/.local/bin/shelfcat` |

## Options

Put options before the command. For example, run `shelfcat --port 13400 up`.

| Option | Default | What it sets |
| --- | --- | --- |
| `--dir` | `shelfcat` in your config folder | The folder for keys, friends, and saved places |
| `--port` | `13390` | The port for the page |
| `--listen` | `127.0.0.1` | The address for the page. To let other devices open it, use `0.0.0.0` |
| `--apps` | `:13391` | The address for apps, once you let them connect |
| `--dialog` | Off | Whether to show problems in a window. Shortcuts use this, because they have no terminal |
| `--verbose` | Off | Whether to print networking details |

## Environment variables

| Variable | What it does |
| --- | --- |
| `SHELFCAT_DIR` | Changes the default for `--dir` |
| `SHELFCAT_LISTEN` | Changes the default for `--listen` |
| `SHELFCAT_SERVICE` | Set it to `1` when Docker or systemd starts and stops Shelfcat. This hides the page's buttons for stopping Shelfcat and starting it at login |
| `TS_CONTROL_URL` | The address of your own Tailscale control server, such as Headscale |

## Files

| System | Folder |
| --- | --- |
| Windows | `%AppData%\shelfcat` |
| Mac | `~/Library/Application Support/shelfcat` |
| Linux | `~/.config/shelfcat` |
| Docker | The `shelfcat` volume |

| File | What's in it |
| --- | --- |
| `state.json` | Your keys, API key, friends, logins, settings, and unfinished transfers |
| `friends.json` | How much you've sent each friend, and when they were last online |
| `listening.json` | Saved places, bookmarks, and listening statistics |
| `incoming` | Books on their way to your Audiobookshelf server. Shelfcat empties this folder by itself |
| `tailscale` | A folder with the keys for Shelfcat's machine on your Tailscale network, if you connected it |
| `control.json` | How `shelfcat` commands reach the running copy |
