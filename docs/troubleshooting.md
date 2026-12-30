# Troubleshooting

If your terminal can't find `shelfcat`, [use its full path](reference.md#commands).

## Connecting to Audiobookshelf

| Problem | What to try |
| --- | --- |
| Shelfcat can't reach your server | Enter an address that works [from the computer running Shelfcat](../README.md#find-the-address-to-enter). In Docker, `localhost` is the container, so use `host.docker.internal` or the server's own address. Check that the firewall on Audiobookshelf's computer allows its port |
| New books don't show up in searches | Wait five minutes. Then check in Audiobookshelf that the API key's user can see them |
| You can't add books to your library | In Audiobookshelf, give the API key's user permission to upload. To add episodes to a podcast you have, they also need permission to update |
| Shelfcat says there's already a folder for a book | Audiobookshelf treats everything in one folder as one book, so Shelfcat doesn't add to it. Rename or remove that folder in your library, and then select **Try again** |
| Sending a book takes longer than five minutes | Audiobookshelf stops an upload after that long. Run Shelfcat on the same network as Audiobookshelf |

## Connecting to friends

| Problem | What to try |
| --- | --- |
| An invite code doesn't work | Check that Shelfcat is running on both computers, and that you pasted the whole code, starting with `shelfcat:`. Codes work once and expire after a day. To replace an unused one, select **Cancel invite** next to it on the **Friends** page, then make another |
| A book you've started won't play in an app, but you can still open it | The friend whose recording you were listening to may be offline, while someone else has one of a different length. Wait for your friend, or discard your progress in the app to start the other one from the beginning |
| A friend shows as offline | Ask them to check that Shelfcat is running and their computer is awake. Shelfcat checks about every 45 seconds, so wait a minute |
| Transfers are slow | When two computers can't connect directly, traffic goes through Tailscale's free relays, which limit speed and come with no guarantees. If you selected **Hide my IP address from friends**, your traffic always uses them. To allow direct connections, turn that off in **Settings**, on the **Privacy** tab, and restart Shelfcat |
| Books from friends of friends are slow | They come through every friend in between. If you and the person who has the book both choose to, you can [connect directly](../README.md#connect-directly) |

## Opening Shelfcat's page or the app

| Problem | What to try |
| --- | --- |
| You forgot the page's password | On Windows, open **Forgot Shelfcat password** from the Start menu. On other systems, run `shelfcat reset-login`, or in Docker, `docker compose exec shelfcat shelfcat reset-login`. Then open the page right away and choose a new username and password. On a server, anyone on your network could choose them until you do. Your friends and settings stay the same |
| You can't open a server's page from another device | Check that Shelfcat is running, and that the server's firewall allows port 13390 |
| Shelfcat can't start its page | Something else is using port 13390. Run `shelfcat --port 13400` to use another one until you next stop Shelfcat. In Docker, change `13390:13390` in `compose.yaml` to `13400:13390` |
| The app can't connect | Enter the whole address from the **Apps** page, including `http://`. Check that your phone is on the same network, and that the firewall on Shelfcat's computer allows port 13391. If you connect through [Tailscale](listen.md#listen-away-from-home), skip the network and firewall checks |

## See Shelfcat's logs

- To see networking details on a desktop computer, stop Shelfcat, then run `shelfcat --verbose` in a terminal.
- To see why Shelfcat didn't start in Docker, run `docker compose logs`.
- To see why it didn't start on a Linux server, run `journalctl --user -u shelfcat`.
