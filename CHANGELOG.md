# What's new

## 0.2

This version mostly fixes problems with saved places, adding books, and connections to friends. Your friends don't have to update at the same time as you.

### Adding books

- Shelfcat waits until all of a book has arrived before sending it to your Audiobookshelf. Before, a book could be saved with a file missing. What has arrived is kept if a friend goes offline or you restart Shelfcat.
- You can add new episodes to a podcast you already have. Only the missing ones are copied. The user your API key belongs to needs permission to update as well as upload.
- If your Audiobookshelf is offline, Shelfcat waits for it and tries again.
- If one friend can't send a book, Shelfcat tries another friend who has it.
- Books from friends who are offline don't hold up the others.
- Each reading of a book gets a folder of its own, so two readings don't get mixed together.
- Books keep the title, author, and reader that your friend has, instead of what the tags in the files say.
- The parts of a book stay in order, even if their names are long, are in folders for each disk, or have other numbers in them.
- A book isn't added twice when the reply from your Audiobookshelf gets lost.
- An upload that's cut off no longer leaves part of a book behind in older versions of Audiobookshelf.
- If a friend replaces a file while you're downloading it, a new recording of another length isn't joined to the old one.
- Adding or downloading an audiobook gets the audiobook, and not the ebook of the same name.
- A cancelled book doesn't come back, and trying again doesn't lose a book, when the disk is full.

### Saved places and listening

- Syncing with Audiobookshelf no longer replaces a newer place with an older one, even if a clock is wrong.
- When you press play, Shelfcat first checks whether you've listened further in Audiobookshelf.
- Apps find out when your place changes somewhere else.
- Your place carries over to a book soon after it's added to your library.
- Your place stays when a book is deleted from Audiobookshelf, or marked as finished or not finished.
- A place you discard stays discarded.
- Places sync when Audiobookshelf has two copies of a book.
- Opening an ebook no longer changes your place in the audiobook.
- What you listen to offline in the iPhone app is no longer refused. It's counted once, and isn't lost if your friend is offline when you reconnect.
- A book you've listened to in Audiobookshelf shows under "Continue listening" again if you had hidden it.
- Places are saved while Audiobookshelf doesn't answer, and older ones never replace newer ones.

### Finding and playing books

- Recordings of different lengths, such as an abridged one and the whole book, no longer get mixed up when a friend goes offline. Your place stays with the one you were listening to, and adding a book gets the one you chose. They still show as one book in the list.
- Having the ebook of a book no longer hides a friend's audiobook of it, even if they only let people search.
- Episodes with the same title each keep their own place.
- A book you found by searching can still be played after your friend restarts Shelfcat.
- If opening a book fails once, you can try again right away.
- If playing on the page stops because of a problem, Shelfcat says so. "Try again" carries on from the same place.
- Apps that ask for books with extra ebooks get the right ones.
- Podcasts with thousands of episodes open, and big libraries sort authors and series faster.

### Friends

- Friends find each other again when a relay server moves to another address or is down for a while.
- A slow Audiobookshelf, yours or a friend's, no longer holds up searches and pages.
- Just after a restart, friends are no longer told that books are gone.
- Paused players, and one friend who downloads a lot, no longer use up all of the places for passing books along.
- You can't connect to the same friend twice by accident. If connecting is interrupted, you can use the same code again.
- When connecting fails, the page keeps the code and name you typed. Leaving the page no longer interrupts connecting.
- Checking the connection to a friend no longer makes Shelfcat forget what they share.
- An invite lasts one day, even if the computer sleeps in between.
- While your IP address is hidden, Shelfcat doesn't connect to relay servers that friends run themselves.
- A very long list from a friend can't fill up your computer's memory.

### The page

- Settings open even when your Audiobookshelf doesn't answer.
- Changing a setting in one tab no longer undoes a change you made in another.
- Pages that are open keep working after Shelfcat restarts.
- Shelfcat asks before removing someone's login, because that also deletes their saved places.
- Screen readers say why signing in failed, and keep their place while the play and transfers pages update.
- Reloading after a problem with a form shows a page instead of an error.
- Disconnecting from Tailscale works from a page that was opened over Tailscale.

### Starting, stopping, and installing

- Starting at login keeps your options, such as the port, and uses the right folder. If you use any, start Shelfcat with them, then turn starting at login off and on again once.
- The Windows installer turns off starting at login when you ask it to.
- `shelfcat stop` waits until Shelfcat has stopped, so you can start it again right away.
- In Docker, set `TZ` to your time zone to count listening towards the right day. The example in `compose.yaml` shows how.
- When Shelfcat runs as a service on Linux, it looks for Audiobookshelf on the same computer.

## 0.1

This is the first release.

- Search, play, and download the audiobooks on your friends' Audiobookshelf servers, and on their friends' if they share that way.
- Add books to your own Audiobookshelf server, by hand or after someone has listened for a while.
- Listen in the Audiobookshelf app or your browser.
- Connect to friends with an invite code. Connections are encrypted, and you don't need to forward ports.
- Choose who can find your books, whether they can browse or only search, and who can see your IP address.
- Run it on Windows, Mac, Linux, or Docker.
