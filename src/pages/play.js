// Remembers the place in this browser, and carries on from one file to the
// next. The page also works without it, by following its links.
(() => {
  const audio = document.querySelector('audio')
  if (!audio) return
  // key names the book or episode. files are in order, and starts says when in
  // the book each begins, if that's known. asked means a link chose the place.
  const { base, files, starts, asked, item, episode, sitting, token, length } = JSON.parse(audio.dataset.book)
  let { key, part } = JSON.parse(audio.dataset.book)
  const slack = 0.5 // as in play.go
  let settled = false // whether currentTime is a place someone has got to
  let saved = 0
  let wanted = Number(audio.src.split('#t=')[1]) // where the current file should start

  const store = (value) => {
    try {
      if (value) localStorage.setItem(key, JSON.stringify({ ...value, length }))
      else localStorage.removeItem(key)
    } catch {} // storage may be full or turned off
  }
  const recall = () => {
    try {
      return JSON.parse(localStorage.getItem(key))
    } catch {
      return null
    }
  }
  // Another recording of the book, such as an abridged one, has its own place.
  const before = recall()?.length
  if (before && length && Math.abs(before - length) > Math.max(60, 0.03 * Math.max(before, length))) key += `/${Math.round(length)}` // as in sameLength
  const now = () => (starts ? starts[part] : 0) + audio.currentTime
  const save = () => {
    if (!settled || audio.ended) return
    saved = Date.now()
    store({ file: files[part], at: audio.currentTime, time: starts ? now() : null })
  }

  // Statistics: how long someone has really listened since the last report.
  let heard = 0
  let since = 0 // when we last added to it, or 0 if nothing is playing
  let reported = Date.now()
  const count = (going) => {
    const t = performance.now()
    if (since) heard += Math.min(t - since, 5000) / 1000 // more means the computer slept
    since = going ? t : 0
  }
  const report = () => {
    reported = Date.now()
    const seconds = heard
    if (seconds < 1) return
    heard = 0
    const body = new URLSearchParams({ token, item, episode, sitting, seconds: seconds.toFixed(1), at: now().toFixed(1) })
    fetch('/listened', { method: 'POST', body, keepalive: true })
      .then((r) => { if (!r.ok) throw r.status })
      .catch(() => { heard += seconds }) // add it to the next one
  }

  const focus = (el) => {
    el.tabIndex = -1
    el.focus({ preventScroll: true })
  }

  // Replacing text, even with the same, makes screen readers lose their place.
  const say = (el, text) => {
    if (el.firstChild) el.firstChild.data = text
    else el.textContent = text
  }
  let shown = [] // the part and link that show last marked

  // show marks the current chapter or part, and says what's next.
  const show = () => {
    let current
    for (const a of document.querySelectorAll('ol a[data-at]')) if (Number(a.dataset.at) <= now() + slack) current = a
    current ??= document.querySelector(`ol a[data-part="${part + 1}"]`)
    if (shown[0] === part && shown[1] === current) return
    shown = [part, current]
    for (const a of document.querySelectorAll('ol a[aria-current]')) if (current && a !== current) a.removeAttribute('aria-current')
    current?.setAttribute('aria-current', 'true')
    if (files.length < 2) return
    say(document.getElementById('part'), `Part ${part + 1} of ${files.length}`)
    const next = document.getElementById('next')
    const last = part + 1 >= files.length
    if (last && next.contains(document.activeElement)) focus(document.querySelector('h1'))
    next.hidden = last
    const a = next.querySelector('a')
    a.dataset.part = part + 2
    a.href = `${location.pathname}?part=${part + 2}`
    say(a, `Next: Part ${part + 2} of ${files.length}`)
  }

  const go = (i, at) => {
    if (i === part && audio.readyState > 0 && !audio.error) {
      audio.currentTime = at
    } else {
      settled = false
      part = i
      wanted = at
      audio.src = `${base}${files[i]}#t=${at}`
    }
    show()
    audio.play().catch(() => {}) // the browser may want a press first
  }
  const goTo = (time) => {
    const i = Math.max(0, starts.findLastIndex((s) => s <= time + slack))
    go(i, Math.max(0, time - starts[i]))
  }

  // Browsers give up for good once a file stops arriving, and their own play
  // button then does nothing.
  const trouble = document.getElementById('trouble')
  const again = document.getElementById('again')
  const failed = () => {
    count(false)
    if (settled) wanted = audio.currentTime
    save()
    trouble.textContent = "This can't be played right now. Whoever has it may have gone offline, or your browser may not support this kind of file."
    again.hidden = false
  }
  audio.addEventListener('error', failed)
  if (audio.error) failed() // it gave up before this script arrived
  again.addEventListener('click', () => {
    trouble.textContent = ''
    go(part, wanted)
  })

  audio.addEventListener('playing', () => {
    trouble.textContent = ''
    if (again === document.activeElement) audio.focus()
    again.hidden = true
    settled = true
    count(true)
  })
  audio.addEventListener('waiting', () => count(false))
  audio.addEventListener('timeupdate', () => {
    if (!settled) return
    if (audio.error) wanted = audio.currentTime // some browsers play what they have first
    show()
    if (since) count(true)
    if (Date.now() - reported > 30000) report()
    if (Date.now() - saved > 5000) save()
  })
  audio.addEventListener('pause', () => {
    count(false)
    save()
    report()
  })
  audio.addEventListener('seeked', () => { // also when a file opens partway through
    settled = true
    show()
    save()
  })
  window.addEventListener('pagehide', () => {
    count(false)
    save()
    report()
  })
  audio.addEventListener('ended', () => {
    if (part + 1 < files.length) go(part + 1, 0)
    else store(null) // next time, start again
  })
  document.addEventListener('click', (e) => {
    const a = e.target.closest('a')
    if (!a || e.button || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return
    if (a.dataset.at) goTo(Number(a.dataset.at))
    else if (a.dataset.part) go(Number(a.dataset.part) - 1, 0)
    else return
    e.preventDefault()
  })

  if (asked) {
    // Reloading should carry on, not go back to where the link led.
    history.replaceState(null, '', location.pathname)
    const at = Number(audio.src.split('#t=')[1])
    store({ file: files[part], at, time: starts ? starts[part] + at : null })
    return
  }
  const place = recall()
  if (!place) return
  const i = files.indexOf(place.file)
  if (i >= 0) go(i, place.at)
  else if (starts && place.time) goTo(place.time) // someone else's copy, in other files
})()
