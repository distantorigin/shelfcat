// Keeps the transfers page up to date. It asks for the page again and copies
// over what changed, so that focus and the reading position stay where they
// are. Without it, the page has a link to refresh.
(() => {
  const box = document.getElementById('transfers')
  const news = document.getElementById('news')
  let failing = false
  let busy = false
  let quiet

  // say has a screen reader read something out. What it says about books is
  // on the page anyway, so only problems are shown.
  const say = (text, show) => {
    news.className = show ? '' : 'unseen'
    news.textContent = text
    clearTimeout(quiet)
    if (text && !show) quiet = setTimeout(() => say(''), 5000)
  }
  const focus = (el) => {
    el.tabIndex = -1
    el.focus({ preventScroll: true })
  }
  const title = (li) => li.querySelector('h2').textContent
  const status = (li) => li.querySelector('p').textContent

  // update makes one book match its new version.
  const update = (old, li) => {
    if (status(old) !== status(li)) old.querySelector('p').firstChild.data = status(li) // screen readers lose their place if it's replaced
    const [bar, newBar] = [old, li].map((x) => x.querySelector('progress'))
    if (bar?.hasAttribute('value') && newBar?.hasAttribute('value')) {
      if (bar.value !== newBar.value) bar.value = newBar.value
    }
    if (old.dataset.stage === li.dataset.stage) return ''

    old.dataset.stage = li.dataset.stage
    if (bar?.hasAttribute('value') !== newBar?.hasAttribute('value')) {
      bar?.remove()
      if (newBar) old.querySelector('p').after(newBar)
    }
    // Leave the button alone if it still does the same, as someone may be
    // about to press it.
    const [form, newForm] = [old, li].map((x) => x.querySelector('form'))
    if (form?.querySelector('button').value !== newForm?.querySelector('button').value) {
      const focused = form?.contains(document.activeElement)
      form?.remove()
      if (newForm) old.append(newForm)
      if (focused) focus(old.querySelector('h2'))
    }
    return `${title(old)}: ${status(old)}`
  }

  const show = (fresh) => {
    const [list, to] = [box, fresh].map((x) => x.querySelector('ul'))
    const lost = () => { if (document.activeElement === document.body) focus(document.querySelector('h1')) }
    const had = box.contains(document.activeElement)
    if (!list || !to) {
      if (list || to) box.replaceChildren(...fresh.childNodes)
      if (had) lost()
      return
    }
    const changes = []
    const keep = new Set()
    let last = null
    for (const li of [...to.children]) {
      let old = document.getElementById(li.id)
      if (old) changes.push(update(old, li))
      else {
        old = li
        if (last) last.after(old)
        else list.prepend(old)
      }
      keep.add(old)
      last = old
    }
    for (const li of [...list.children]) if (!keep.has(li)) li.remove()
    const [clear, want] = [box, fresh].map((x) => x.querySelector('#clear'))
    if (clear && !want) clear.remove()
    if (!clear && want) box.append(want)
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
      const r = await fetch('/transfers', { signal: AbortSignal.timeout(10000) })
      if (r.redirected) return location.reload() // to sign in again
      if (!r.ok) throw r.status
      const fresh = new DOMParser().parseFromString(await r.text(), 'text/html').getElementById('transfers')
      if (failing) say('')
      failing = false
      show(fresh)
    } catch {
      if (!failing) say("Can't reach Shelfcat, so this page may be out of date. It keeps trying.", true)
      failing = true
    }
    busy = false
    timer = setTimeout(check, 2000)
  }
  document.addEventListener('visibilitychange', check)
  timer = setTimeout(check, 2000)
})()
