#!/bin/sh
# What Shelfcat.app runs: it opens the page, and starts Shelfcat first if it
# isn't running. It ends right away, so that opening the app again works.
nohup "$(dirname "$0")/shelfcat" --dialog >/dev/null 2>&1 &
