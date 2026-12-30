# Install Shelfcat

You need one copy of Shelfcat, even if you listen on several devices. Install it on a computer that's usually on, because friends can only reach your books while it's running.

- [Install on a desktop computer](#install-on-a-desktop-computer) if you have a Windows, Mac, or Linux computer to run it on. Your Audiobookshelf server can be on a different machine.
- [Install on a server](#install-on-a-server) to run Shelfcat on a home server or NAS. You then use its page from a browser on another device.

## Get the files

Download the file for your system from the [latest release](https://github.com/distantorigin/shelfcat/releases/latest).

| System | File |
| --- | --- |
| Windows | `shelfcat-windows-setup.exe` |
| Windows, without installing | `shelfcat-windows.zip` |
| Mac | `shelfcat-mac.zip` |
| Linux | `shelfcat-linux.zip` |
| Docker | `compose.yaml`. It [gets everything else itself](#use-docker) |

Your computer may warn you about Shelfcat, because it isn't signed by a registered company. The steps below say how to continue.

## Install on a desktop computer

### Windows

1. Open `shelfcat-windows-setup.exe`. It doesn't need an administrator.
2. If Windows says it protected your PC, select **More info**, then **Run anyway**.
3. Leave **Start automatically when I log in** selected.
4. On the last page, leave **Open Shelfcat now** selected and select **Finish**.

Shelfcat's page opens in your browser. To get back to it later, open **Shelfcat** from the Start menu.

To run Shelfcat without installing it, extract `shelfcat-windows.zip` and open `shelfcat.exe`. Closing its window stops Shelfcat.

### Mac

1. Open `shelfcat-mac.zip` to extract it.
2. Drag **Shelfcat** into your Applications folder.
3. Open **Shelfcat** from Applications.
4. If your Mac refuses to open it, go to **System Settings > Privacy & Security** and select **Open Anyway**.

Shelfcat's page opens in your browser. To get back to it later, open the app again.

### Linux

1. Extract `shelfcat-linux.zip`.
2. In a terminal, go to the extracted `shelfcat` folder and run the install script. It doesn't need root.

   ```sh
   ./install.sh
   ```

3. Open **Shelfcat** from your applications menu.

Shelfcat's page opens in your browser. To get back to it later, open Shelfcat again.

**Next step:** Choose a username and password, then [connect your Audiobookshelf server](../README.md#connect-your-audiobookshelf-server) and [your friends](../README.md#connect-a-friend).

## Install on a server

Shelfcat runs on ordinary 64-bit Intel and AMD servers (x86-64) and on 64-bit ARM ones, such as a Raspberry Pi with a 64-bit system. The server doesn't need a screen.

In these steps, replace `SERVER-ADDRESS` with the server's address on your network, such as `192.168.1.20`. On most Linux servers, `hostname -I` shows it. If you see several, use the one that looks like the addresses of your other devices. If your devices can find the server by a name on your network, such as `nas` or `nas.local`, you can use that instead.

> [!WARNING]
> Don't open Shelfcat's ports to the internet. Its page and its connection to apps aren't encrypted, so other people could read your passwords. To use Shelfcat away from home, [connect it to Tailscale](listen.md#listen-away-from-home).

### Use Docker

You need Docker with Compose.

1. On the server, make a folder for Shelfcat and download the example `compose.yaml` into it:

   ```sh
   mkdir shelfcat
   cd shelfcat
   curl -LO https://github.com/distantorigin/shelfcat/releases/latest/download/compose.yaml
   ```

2. If you need to, change `compose.yaml` to suit your server. Then start Shelfcat:

   ```sh
   docker compose up -d
   ```

3. Right away, open `http://SERVER-ADDRESS:13390` in a browser on your network.
4. Choose a username and password. Until you do, anyone on your network could choose them.

Docker starts Shelfcat again when the server restarts. Your friends and settings are in a Docker volume called `shelfcat`.

To build Shelfcat yourself instead, clone the repository and follow the note in its `compose.yaml`.

**Next step:** [Connect your Audiobookshelf server](../README.md#connect-your-audiobookshelf-server) and [your friends](../README.md#connect-a-friend).

### Use Linux without Docker

These steps set up Shelfcat as a systemd service that runs under your own account.

1. Download `shelfcat-linux.zip` on the server, or copy it there, and extract it.
2. In the extracted `shelfcat` folder, run the install script. It doesn't need root.

   ```sh
   ./install.sh
   ```

3. Copy the service file to the folder where systemd looks for it:

   ```sh
   mkdir -p ~/.config/systemd/user
   cp shelfcat.service ~/.config/systemd/user/
   ```

4. Start the service:

   ```sh
   systemctl --user daemon-reload
   systemctl --user enable --now shelfcat
   ```

5. Let it run while you're logged out:

   ```sh
   sudo loginctl enable-linger "$USER"
   ```

6. If the server has a firewall, allow ports 13390 (Shelfcat's page) and 13391 (Audiobookshelf apps) from your own network.
7. Right away, open `http://SERVER-ADDRESS:13390` in a browser on your network.
8. Choose a username and password. Until you do, anyone on your network could choose them.

To see whether the service is running, use `systemctl --user status shelfcat`. Keep the extracted folder, because you need `install.sh` to remove Shelfcat.

**Next step:** [Connect your Audiobookshelf server](../README.md#connect-your-audiobookshelf-server) and [your friends](../README.md#connect-a-friend).

## Start and stop Shelfcat

Friends and apps can only connect while Shelfcat is running and its computer is awake. Closing the page in your browser doesn't stop it. If you started it in a terminal, closing that window does.

| Installed on | Start it automatically | Stop it |
| --- | --- | --- |
| Desktop computer | In **Settings**, on the **General** tab, select **Start Shelfcat when I log in to this computer**. The Windows installer also offers this | On the same tab, select **Stop Shelfcat now** |
| Docker | Already set up | `docker compose stop` |
| Linux server | Already set up | `systemctl --user stop shelfcat` |

To start it again on a desktop computer, open Shelfcat. On a server, use one of these commands:

| Installed on | Start it | Restart it |
| --- | --- | --- |
| Docker | `docker compose up -d` | `docker compose restart` |
| Linux server | `systemctl --user start shelfcat` | `systemctl --user restart shelfcat` |

Run `docker compose` commands in the folder that has `compose.yaml`.

## Update Shelfcat

When there's a new version, Shelfcat's **Search** and **Settings** pages say so. It checks GitHub when it starts and once a day. To turn that off, go to **Settings**, and on the **General** tab, clear **Tell me about new versions**.

Shelfcat doesn't update itself. Updating keeps your friends and settings. Apart from Docker, start by [downloading the new version](#get-the-files).

| Installed on | How to update |
| --- | --- |
| Windows | Run the new installer |
| Mac | In **Settings**, on the **General** tab, select **Stop Shelfcat now**. Then replace the app in Applications |
| Linux desktop | Run the new `./install.sh`, then open Shelfcat again |
| Docker | Run `docker compose pull`, then `docker compose up -d` |
| Docker, built from source | Run `git pull`, then `docker compose up -d --build` |
| Linux server | Run the new `./install.sh`, then `systemctl --user restart shelfcat` |

## Remove Shelfcat

Removing Shelfcat leaves your friends and settings in place, in case you install it again. To delete those too, see [Files](reference.md#files).

| Installed on | How to remove it |
| --- | --- |
| Windows | In Windows, go to **Settings > Apps** and uninstall Shelfcat |
| Mac | In Shelfcat's **Settings**, on the **General** tab, turn off starting at login if it's on, and select **Stop Shelfcat now**. Then drag the app to the Trash |
| Linux desktop | Run `./install.sh --remove` |
| Docker | Run `docker compose down`. To delete your friends and settings as well, add `-v` |
| Linux server | Run `systemctl --user disable --now shelfcat`, then `./install.sh --remove`. Then delete `~/.config/systemd/user/shelfcat.service` |
