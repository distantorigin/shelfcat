// Keeps the table of friends up to date. It asks for the page again and copies
// over what changed, so that focus, the reading position and an open question
// stay where they are. Without it, the page has a link to refresh.
(() => {
  const box = document.getElementById('list')
  const news = document.getElementById('news')
  let failing = false
  let busy = false
  let quiet

  // say has a screen reader read something out. It's on the page anyway, so
  // only problems are shown. Speeds and totals are never read out, as they
  // change all the time.
  const say = (text, show) => {
    news.className = show ? '' : 'unseen'
    news.textContent = text
    clearTimeout(quiet)
    if (text && !show) quiet = setTimeout(() => say(''), 5000)
  }
  const heading = document.getElementById('friends')
  const lost = () => {
    if (document.activeElement !== document.body) return
    heading.tabIndex = -1
    heading.focus({ preventScroll: true })
  }
  const rows = (x) => [...x.querySelectorAll('tbody tr')]
  const status = (row) => row.cells[row.cells.length - 3].textContent

  // update makes one friend match their new version. The last cell has the
  // button, which stays the same.
  const update = (old, row) => {
    const was = status(old)
    for (let i = 1; i < row.cells.length - 1; i++) {
      const [cell, text] = [old.cells[i], row.cells[i].textContent]
      if (cell.textContent === text) continue
      if (cell.firstChild) cell.firstChild.data = text // screen readers lose their place if it's replaced
      else cell.textContent = text
    }
    const now = status(old)
    return was === now ? '' : `${row.dataset.name} is ${now.toLowerCase()}`
  }

  const show = (fresh) => {
    const had = box.contains(document.activeElement)
    const [body, to] = [box, fresh].map((x) => x.querySelector('tbody'))
    if (!body || !to) {
      if (body || to) box.replaceChildren(...fresh.childNodes)
      if (had) lost()
      return
    }
    const before = new Map(rows(box).map((row) => [row.dataset.name, row]))
    const changes = []
    let last = null
    for (let row of rows(fresh)) {
      const name = row.dataset.name
      const old = before.get(name)
      // An invite has fewer cells than a friend.
      if (old?.cells.length === row.cells.length) {
        if (row.cells.length > 3) changes.push(update(old, row))
        before.delete(name)
        row = old
      } else {
        if (old && row.cells.length > 3) changes.push(`${name} has joined`)
        if (last) last.after(row)
        else body.prepend(row)
      }
      last = row
    }
    for (const row of before.values()) row.remove()
    if (had) lost()
    const text = changes.filter(Boolean).join('. ')
    if (text) say(text)
  }

  let timer
  const check = async () => {
    if (busy) return
    clearTimeout(timer)
    if (document.hidden) return // until someone looks again
    busy = true
    try {
      const r = await fetch('/friends?live', { signal: AbortSignal.timeout(10000) })
      if (r.redirected) return location.assign('/friends') // to sign in again
      if (!r.ok) throw r.status
      const fresh = new DOMParser().parseFromString(await r.text(), 'text/html').getElementById('list')
      if (failing) say('')
      failing = false
      show(fresh)
    } catch {
      if (!failing) say("Can't reach Shelfcat, so this page may be out of date. It keeps trying.", true)
      failing = true
    }
    busy = false
    timer = setTimeout(check, 1000)
  }
  document.addEventListener('visibilitychange', check)
  timer = setTimeout(check, 1000)
})()
