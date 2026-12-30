# AGENTS.md

Instructions for coding agents, and anyone else changing this code. [README.md](README.md) and the guides it links to explain what Shelfcat does and how people use it; read those first.

Shelfcat is one Go program, all in `package main`, with no web framework or database, and four small scripts, `play.js`, `friends.js`, `transfers.js` and `settings.js` in `src/pages/`.

## Commands

Run these in the main folder:

| Task | Command |
| --- | --- |
| Build | `go run ./build` (puts the program in `bin`) |
| Check everything | `go run ./build check` (formatting, `go vet` for all three systems, and the tests; about a minute) |
| Make the downloads | `go run ./build release` (puts them in `dist`) |
| Run one test | `go test -run '^TestPlaces$' ./src` |
| Find data races | `go test -race -tags ts_omit_desktop_sessions ./src` (needs cgo and a C compiler) |
| Try random input | `go test -run '^$' -fuzz '^FuzzCleanFiles$' -fuzztime 10s ./src` |
| Measure speed | `go test -run '^$' -bench . ./src` |

Before calling a change done, run `go run ./build check`. Also look for data races if you touched locking, goroutines or anything that runs in the background. `.github/workflows/ci.yml` runs both on GitHub, tries the Docker example, and makes the downloads.

To try the program by hand, always pass a separate folder and ports, so that you don't touch the user's real keys, friends or running copy:

    go run ./src --dir ./tmp-shelfcat --port 13490 --apps 127.0.0.1:13491 up

Stop it with `go run ./src --dir ./tmp-shelfcat stop`, then delete the folder. It contains private keys. Running it this way connects to Tailscale's public relays; the tests use a local one.

## Where things are

| Folder | What's in it |
| --- | --- |
| `src/` | Shelfcat and its tests |
| `src/pages/` | The page's HTML templates and scripts, which are built into the program |
| `README.md` | How Shelfcat works, connecting, sharing and privacy. The downloads include it |
| `docs/` | Guides for things people only look up when they need them. README.md links to them, and the downloads include them. The page links to a heading in `install.md`, so keep its name |
| `build/` | The build command. `release.go` makes the downloads. It isn't part of Shelfcat |
| `packaging/` | The Windows installer script, Mac app, Linux install script and service, icons, and the Dockerfile for the ready-made image, which copies in finished programs |
| `compose.yaml` | The Docker example. `docs/install.md` links to the one on `main`. It uses the ready-made image |
| `Dockerfile` | Builds an image from source |
| `CHANGELOG.md` | What's new in each version, for the people who use Shelfcat |

Go projects often use `cmd` and `internal` instead of `src`. This one keeps its single program in `src` on purpose.

In `src/`:

| File | What it does |
| --- | --- |
| `main.go` | Command line. Starts Shelfcat, or passes the command to the one that's running |
| `node.go` | `Node`, which ties everything together: startup, pairing, removing friends, who's online |
| `tunnel.go` | Connections to and from friends, and recovering when one goes dead |
| `contacts.go` | What we remember about each friend: speeds, how much we've received and sent, and when they were last online |
| `search.go` | Everything friends can ask for, and searching everyone at once |
| `onward.go` | Lists of books for friends, and passing them along any number of steps |
| `direct.go` | Skipping the friends in between: introductions, direct connections, and the server for guests |
| `handles.go` | The stand-ins for book IDs that friends see |
| `abs.go` | Client for our own Audiobookshelf, the in-memory book index, safe filenames, uploads |
| `details.go` | One book in full: files, chapters, episodes, covers |
| `transfer.go` | Fetching books from friends, resuming, the queue of books to add, and adding ones people keep listening to |
| `catalog.go` | Everyone's books combined into one library, for apps |
| `apps.go` | The Audiobookshelf-compatible server that apps connect to: its routes, and turning it on |
| `apps_login.go`, `apps_library.go`, `apps_items.go`, `apps_play.go`, `apps_me.go`, `apps_socket.go` | What that server answers: logging in; libraries; books and files; playing; places and statistics; live updates |
| `listening.go` | Saved places, bookmarks and statistics, and syncing places with our own Audiobookshelf |
| `signin.go` | The page's username and password: choosing them, signing in, cookies |
| `web.go`, `pages/friends.js`, `pages/transfers.js`, `pages/settings.js` | The page, and the API the command line uses. Two scripts keep the friends and transfers pages up to date without moving focus. The third turns the settings into tabs, and saves forms marked `data-auto` when something in them changes (`applied` answers it). The tests don't run the scripts, so try changes to them in a browser |
| `play.go`, `pages/play.js` | Playing books on the page. The script saves the place in the browser and goes on to the next file. It shares `apps_items.go`'s way of sending files. The tests don't run the script, so try changes to it in a browser |
| `version.txt`, `version.go` | The version number. To change it, edit only `version.txt`: the program, the downloads, the Windows installer and the Mac app all get it from there |
| `updates.go` | Asking GitHub about new versions |
| `state.go` | Saved state, invite codes, checking names and addresses |
| `tailnet.go` | Joining someone's Tailscale network as a machine, so their devices can reach the page and apps server from anywhere |
| `startup_windows.go`, `startup_other.go` | Starting at login |

### The servers

The first two are also served on the user's Tailscale network, on ports 80 and 13391, if they connect it. That is separate from the friends' tunnels.

| Server | Listens on | Who can use it |
| --- | --- | --- |
| Page (`web.go`, `signin.go`) | `127.0.0.1:13390`, or wherever `--listen` says | Whoever has the username and password. Commands use a token from `control.json` instead |
| Apps (`apps.go`) | `:13391`, off by default | The local network, with a login |
| Friends (`search.go`, `node.go`) | Inside the encrypted tunnel only | Friends, identified by their tunnel key, and unused invites, which can only pair |
| Guests (`direct.go`) | Inside a tunnel of its own, only while there are guests | People beyond our friends, each with a key for one book's files |

Friends can make these requests, all under `/.shelfcat/`: `pair`, `hello`, `search`, `books`, `shared-books`, `book/{id}`, `book/{id}/cover`, `book/{id}/{file}` and `book/{id}/direct`. Guests can only make `hello` and `book/it/{file}`.

### Words used in the code

- **Handle:** what a friend sees instead of a book's ID. It works for that friend only.
- **Source:** where a book can be fetched, written `friend/handle`, or `/id` for our own library.
- **Item:** a book in the combined catalogue, whoever has it.
- **Recording:** copies of a book that are about the same length (`sameLength`). An abridged and a whole one can be the same item, but a place in one must never be used in the other.
- **Section:** one of the libraries that apps see: everything, or only what's from friends.
- **Place:** how far someone is in a book. The type is `Progress`.
- **Wide:** to do with friends of friends, and people further away. `ShareWide` lets them find our books, and is off by default. `NearOnly` turns off seeing theirs and passing things along, which are on by default.
- **Closed stacks:** our books can be searched for, but not listed. The setting is `ClosedStacks`.
- **Onward:** what a friend lets us pass along, or what we pass along to them. **Steps** are how many friends passed a book along.
- **Guest:** someone we don't know who may fetch one book from us directly. The one asking has a **link**.
- **Sitting:** one time that someone listened to something, for statistics.
- **Relay:** usually one of Tailscale's servers. In `scopeRelay` and `relayed`, it means a friend passing books along.

## Rules to keep

These protect people's privacy, security or data. Don't loosen one unless the user asks for it.

### Friends' data and requests

- **Don't trust anything from a friend.** Clean it with `Book.tidy`, `Details.tidy`, `cleanFiles` and `safeHTML`, and limit its size. Cleaning happens on both ends, because a friend may be running changed code.
- **Never show a friend a real Audiobookshelf ID.** Use `handles.issue`. Turn a handle back into a book with `Node.resolve`.
- **Check IDs against our own index** (`Library.has`) before using them in a request to Audiobookshelf.
- **Look the friend up on every request,** as `serveTunnel` does, so that removing someone works at once.
- **Don't reveal who has a book.** Results shown to people don't name the friend, and replies to a friend mix our books with ones passed along.
- **With `ClosedStacks` on, never list our own books,** in `books` or `shared-books`, and keep the lower limit on what a search finds.
- **Searches go one step past a friend, never further.** A `scopeRelay` request must not be passed on, must only be answered if `ShareWide` is on, and isn't sent to friends who said it's off (`friendsOnward`).
- **Lists go up to `maxSteps`, and only with agreement.** Our own books go in `shared-books` only if `ShareWide` is on, and requests for them are checked again every time (`resolve`). Never pass along what's in a friend's `books`, because they may not have agreed to it.
- **The same books must always give the same list** (`listFor`). Lists go round in circles of friends, and would otherwise never stop changing.
- **Direct connections need both ends to agree,** as they show each other's IP address. `Direct` is off by default, and `State.direct` also checks `HideIP`. Don't start a connection, or answer an introduction, without checking it.
- **Never give a stranger our usual address or key.** Friends all know it, so it would say who we are. Guests get a server with a new identity, and links use a new key.
- **Check the relay in a stranger's address** (`checkRelay`). It could otherwise make us connect to devices on the user's network. While `HideIP` is on, check friends' relays too (`friendsRelay`), because they could run one to see who connects.
- **Only contact GitHub for new versions,** when starting, once a day, and an hour after a failure, and never if `NoUpdates` is set. Don't send it anything about the user, including which version they have. Shelfcat must not download or install updates by itself.
- **Keep error details to ourselves.** Friends get general messages; details go to `logf`.

### Keys and logins

- The Audiobookshelf key must never follow a redirect, or be sent to an address other than the one it was saved with.
- Everything on the page goes through `web.admit`, which requires signing in. Don't serve anything around it, and don't show `pageToken` to someone who isn't signed in.
- The page must keep requiring a token on every POST except signing in, and keep its Content-Security-Policy. The policy blocks scripts, so pages have to work without JavaScript. The play, friends, transfers and settings pages are the exceptions: each may run its own script, which a new nonce allows each time (`allowScript`), and the play page may load audio and images from Shelfcat. Don't use `'unsafe-inline'` or `'self'` for scripts. They must all still work without their scripts.
- On the apps server, wrap new routes in `user(...)` so that they need a login. The routes registered with `open(...)` are deliberate exceptions.
- Never print or log `state.json`, `control.json`, invite codes, keys or passwords.

### Saved data

- **Change state only through `Node.update`,** and replace `Friend`, `Invite` and `Login` values instead of modifying them. Other goroutines read them without a lock.
- **Write files with `writeJSON`.** It replaces the file in one step and retries when Windows has it locked.
- **Keep old files readable.** People have `state.json` and `listening.json` files from earlier versions.
- **Don't change how IDs are made** without a plan for existing data. Apps and saved places refer to books by IDs that come from `normal`, `Book.key`, `itemKey` and the labels passed to HMAC. Changing any of these loses people's places.
- **Keep the friend protocol compatible.** It has no version number, and friends update at different times. Add optional fields; don't rename or repurpose existing ones.

## Tests

`helpers_test.go` has what most tests need:

- `testRelay` runs a relay on this machine, so tests don't need the internet.
- `newDir` and `start` make and run a Shelfcat; `pair` connects two. It already has a login, and `get` and `post` are signed in. `freshShelfcat` and `newBrowser`, in `signin_test.go`, start from nothing.
- `newFakeABS` is a pretend Audiobookshelf, and `share` connects it.
- `fakeTailscale`, in `tailnet_test.go`, is a Tailscale network with a device on it.
- `eventually` and `waitOnline` wait for something to happen. Use them instead of a fixed sleep.
- `newPhone`, in `apps_test.go`, is a pretend Audiobookshelf app.

When you add tests:

- Call `t.Parallel()`, unless the test changes a global variable.
- Use port 0, `t.TempDir()` and the helpers. Never use the real config folder or the real startup setting; `startup_windows_test.go` shows how to avoid the latter.
- Add a fuzz test for new code that parses something a friend sends.

`cli_test.go` runs the test program again as Shelfcat, so that code doesn't count towards coverage. Set `SHELFCAT_TEST_EXE` to test a finished program instead. Do this with a release build after changing `tailnet.go` or updating Tailscale, because releases leave out parts of it:

    SHELFCAT_TEST_EXE=/full/path/to/shelfcat.exe go test -count=1 -run 'TestCommandLine|TestHideIP|TestTailscaleAfterRestart' ./src

### Testing with a real Audiobookshelf

`real_test.go` is skipped unless `SHELFCAT_TEST_ABS` is set to the folder of a built copy of Audiobookshelf's source. It needs `ffmpeg` and `ffprobe`, and Node, whose location can go in `SHELFCAT_TEST_NODE`. Run it after changing how Shelfcat talks to Audiobookshelf, because the pretend one only covers what it was written to copy.

With the same settings, `compare_test.go` sends the same requests to a real Audiobookshelf and to a Shelfcat that shares it, and fails if their replies differ. Run it after changing what the apps server says:

    go test -count=1 -run TestSameAsAudiobookshelf ./src

If a difference is meant to be there, add it to `meantToDiffer` with the reason. Audiobookshelf's own tests can't be used for this, because they call its code directly.

## Style

- Match the code around you: short functions, short names, and `// ---- Heading ----` between sections of a file.
- Comments say why, or what isn't obvious. Don't restate the code.
- Write text that users see in plain, short sentences, without jargon. Error messages say what went wrong from the user's side.
- Prefer the standard library. Ask before adding a dependency. Its license has to allow being included in the downloads; `build/release.go` collects the notices, and stops if it can't find one.
- When behavior changes, update README.md or the guide in `docs/` that covers it. When a rule, file or command changes, update this file.

## Release a version

Only do this when the user asks. It's public straight away, and running copies tell people about it within a day.

1. Change `src/version.txt`. Use only numbers, such as `0.2` or `0.2.1`, because Shelfcat ignores other versions.
2. Add a section for it to `CHANGELOG.md`, in the words of the people who use Shelfcat. `go run ./build release` stops if there isn't one.
3. Commit, push, and wait for CI to pass.
4. Push a tag that matches: `git tag v0.2`, then `git push origin v0.2`.

`.github/workflows/release.yml` then runs CI again, and publishes what it made: the Docker image at `ghcr.io/distantorigin/shelfcat`, then the release. If it fails partway, run it again. To withdraw a version, delete its release and go back to an earlier image for `latest`.

## Packaging

- `SHELFCAT_SERVICE` is set in Docker, and in `packaging/linux/shelfcat.service`. It hides starting and stopping from the page. In a container, the Apps page leaves out the container's own addresses.
- Shortcuts pass `--dialog`, because without a terminal nobody would see an error.
- The installer and `startup_windows.go` use the same registry value for starting at login. Keep them the same.
- To try the installer without touching the user's Shelfcat, set `SHELFCAT_DIR` to a temporary folder first. It stops whichever copy uses that folder.

## Pitfalls

- **Don't ask Tailscale for a second sign-in link while one is on its way.** It registers a second machine with the same address, and then neither can be reached reliably. See `askAgain`.
- **`Hide my IP address` needs a restart.** The networking code reads `TS_DEBUG_ALWAYS_USE_DERP` when it opens its sockets, so `main.go` sets it before starting the node.
- **A friend who restarts leaves a dead tunnel** that swallows data without an error. `remote.session` checks for this after five quiet seconds. Send requests to friends through `Node.ask` so that they get this check.
- **On Windows, `-race` without that tag crashes** with a `checkptr` error in Tailscale's `ipn/desktop`. It isn't a race in our code, and the downloads leave that part out anyway.
- **`onlineTimeout` is long on purpose.** After a restart, the first handshake often goes to an old address, and the tunnel only retries after five seconds. A shorter limit makes reconnecting unreliable.
- **Don't send Audiobookshelf a book before all of it is here.** It allows five minutes for an upload, and if a file pauses for a minute, it saves the book without that file and still replies OK. `Library.Add` keeps the files in `incoming` first. Send the text fields last, because versions before 2.38 also save what they have if an upload is cut off, unless they don't know where to put it.
- **Describe uploaded books in a `metadata.opf`,** not a `metadata.json`. Audiobookshelf prefers a `metadata.json` in the folder to what people have corrected since.
- **Audiobookshelf sets a place to 0 when a finished book is marked as not finished,** and ignores the place sent with it. `placeSteps` sends such changes one at a time.
- **Audiobookshelf deletes a saved place by the place's own ID,** not the book's.
- **Apps are often older than the server they talk to.** The sign-in reply has a `token`, which Audiobookshelf 3 dropped, because BookPlayer 6.1 needs it. `apps_bookplayer_test.go` makes the same requests as BookPlayer. When an app doesn't work, read its released version, not its latest code.
- **The app server copies Audiobookshelf 3.0.1** (`absVersion`). Check changes to its replies against that version's source.
- **On Windows, `go test` may end with `unlinkat ... Access is denied`** after the tests pass. It couldn't delete its temporary program. Look for the `ok` line to see the result.
- **`bin/shelfcat.exe` can't be rebuilt while it's running.** Ask the user before stopping a copy you didn't start.
