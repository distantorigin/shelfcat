// Remembers the place in this browser, and carries on from one file to the
// next. The page also works without it, by following its links.
(() => {
  const audio = document.querySelector('audio')
  if (!audio) return
  // key names the book or episode. files are in order, and starts says when in
  // the book each begins, if that's known. asked means a link chose the place.
  const { key, base, files, starts, asked } = JSON.parse(audio.dataset.book)
  let { part } = JSON.parse(audio.dataset.book)
  const slack = 0.5 // as in play.go
  let settled = false // whether currentTime is a place someone has got to
  let saved = 0

  const store = (value) => {
    try {
      if (value) localStorage.setItem(key, JSON.stringify(value))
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
  const now = () => (starts ? starts[part] : 0) + audio.currentTime
  const save = () => {
    if (!settled || audio.ended) return
    saved = Date.now()
    store({ file: files[part], at: audio.currentTime, time: starts ? now() : null })
  }

  // show marks the current chapter or part, and says what's next.
  const show = () => {
    let current
    for (const a of document.querySelectorAll('ol a[data-at]')) if (Number(a.dataset.at) <= now() + slack) current = a
    current ??= document.querySelector(`ol a[data-part="${part + 1}"]`)
    for (const a of document.querySelectorAll('ol a[aria-current]')) if (current && a !== current) a.removeAttribute('aria-current')
    current?.setAttribute('aria-current', 'true')
    if (files.length < 2) return
    document.getElementById('part').textContent = `Part ${part + 1} of ${files.length}`
    const next = document.getElementById('next')
    next.hidden = part + 1 >= files.length
    const a = next.querySelector('a')
    a.dataset.part = part + 2
    a.href = `${location.pathname}?part=${part + 2}`
    a.textContent = `Next: Part ${part + 2} of ${files.length}`
  }

  const go = (i, at) => {
    if (i === part && audio.readyState > 0) {
      audio.currentTime = at
    } else {
      settled = false
      part = i
      audio.src = `${base}${files[i]}#t=${at}`
    }
    show()
    audio.play().catch(() => {}) // the browser may want a press first
  }
  const goTo = (time) => {
    const i = Math.max(0, starts.findLastIndex((s) => s <= time + slack))
    go(i, Math.max(0, time - starts[i]))
  }

  audio.addEventListener('playing', () => { settled = true })
  audio.addEventListener('timeupdate', () => {
    if (!settled) return
    show()
    if (Date.now() - saved > 5000) save()
  })
  audio.addEventListener('pause', save)
  audio.addEventListener('seeked', () => { // also when a file opens partway through
    settled = true
    show()
    save()
  })
  window.addEventListener('pagehide', save)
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
