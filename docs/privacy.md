# Privacy and security

## What Shelfcat protects

- **Connections:** Traffic between you and each friend is encrypted. Relays can't read it.
- **Who can connect:** Only people you invite can connect. Each invite code works once and expires after a day.
- **What friends can do:** They can search and download the books you share. They never see your API key.
- **Shelfcat's page:** It needs your username and password. Other devices can only open it if you run Shelfcat on a server or connect it to Tailscale.
- **Names:** Search results don't say who has a book, and the names you give friends stay on your computer.

Removing a friend cuts them off immediately, including downloads in progress.

## What others can see

- **Your IP address:** Friends can see it, unless you select **Hide my IP address from friends** in **Settings**, on the **Privacy** tab, and [restart Shelfcat](install.md#start-and-stop-shelfcat). Everything then goes through relays, which is slower. The relay can always see your address.
- **Your searches:** A friend's computer receives your searches and knows they came from you. Shelfcat doesn't record them, but someone could change their copy so that it does.
- **Friends of friends:** While **See books from people beyond my friends** is on, which is the default, your searches also reach your friends' friends, if they share that way. They can tell which friend passed a search along, but not that you sent it. Searches don't go further than that.
- **People beyond your friends:** If you turn on **Share my books with people beyond my friends**, people you don't know can see the titles you share and download the books. They can't tell whose they are, only roughly how many friends away.
- **Closed stacks:** Friends can see a list of the books you share, unless you [only let people search](connect.md#let-people-search-but-not-browse).
- **Books passed along:** When a book comes through friends, each of them could read or change it, because it's only encrypted between one friend and the next. Shelfcat just passes it on, but someone could change their copy. They could also interfere when a direct connection is set up, to learn either person's IP address or send a different file.
- **Direct connections:** If you turn on **Connect directly to people beyond my friends**, people you don't know can see your IP address when a book goes between you. If you also share your books with them, anyone who can find those books could get your address on purpose. They don't get your name, but someone who already knows your address could recognize it. This is off by default.
- **Listening statistics:** Whoever runs the Shelfcat you log in to can see how long you've listened.
- **What you play:** When you play a friend's book, their computer can see which parts of which files you fetch.
- **Who has a book:** Search results don't say, but someone determined could work it out.
- **Friends in common:** All your friends see the same Shelfcat address for you. Two of them comparing notes could tell that they both know you.
- **GitHub:** When it starts, and once a day, Shelfcat asks GitHub whether there's a new version. GitHub can see your IP address, but nothing about your books or friends. To turn this off, go to **Settings**, and on the **General** tab, clear **Tell me about new versions**.
- **Tailscale:** If you connect Shelfcat to it, Tailscale knows about that machine, like any other of yours. It can't read your traffic, and Shelfcat doesn't send it logs.

## Protect your keys

Keep `state.json` private. It holds your keys and your Audiobookshelf API key, and anyone who copies it can pretend to be you. To find it, see [Files](reference.md#files).
