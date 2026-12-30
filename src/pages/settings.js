// Turns the sections of the settings page into tabs, and saves some settings
// as soon as they change. Without it, everything is on one long page, and
// those settings have a button to save them.
(() => {
  const nav = document.getElementById('tabs')
  const news = document.getElementById('news')

  let quiet
  const say = (text, bad) => {
    clearTimeout(quiet)
    news.textContent = '' // so that the same text twice is read out twice
    quiet = setTimeout(() => {
      news.className = bad ? 'bad toast' : 'note toast'
      news.textContent = text
      // Anything longer stays, to give people time to read it.
      if (text === 'Saved.') quiet = setTimeout(() => { news.textContent = '' }, 4000)
    }, 50)
  }

  // ---- Tabs ----

  const list = document.createElement('div')
  list.setAttribute('role', 'tablist')
  list.setAttribute('aria-label', nav.getAttribute('aria-label'))
  const tabs = [...nav.querySelectorAll('a')].map((a) => {
    const panel = document.querySelector(a.getAttribute('href'))
    const tab = document.createElement('button')
    tab.type = 'button'
    tab.id = `tab-${panel.id}`
    tab.textContent = a.textContent
    tab.setAttribute('role', 'tab')
    tab.setAttribute('aria-controls', panel.id)
    panel.setAttribute('role', 'tabpanel')
    panel.setAttribute('aria-labelledby', tab.id)
    panel.tabIndex = 0
    tab.addEventListener('click', () => show(tab))
    list.append(tab)
    return tab
  })
  const show = (tab) => {
    for (const t of tabs) {
      const on = t === tab
      t.setAttribute('aria-selected', on)
      t.tabIndex = on ? 0 : -1
      document.getElementById(t.getAttribute('aria-controls')).hidden = !on
    }
    // Reloading comes back to this tab, and doesn't send a form again.
    history.replaceState(null, '', `/settings?tab=${tab.getAttribute('aria-controls')}`)
  }
  list.addEventListener('keydown', (e) => {
    if (e.ctrlKey || e.altKey || e.metaKey || e.shiftKey) return
    const i = tabs.indexOf(document.activeElement)
    const to = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: -1 }[e.key]
    if (i < 0 || to === undefined) return
    e.preventDefault()
    const tab = tabs.at(to % tabs.length)
    show(tab)
    tab.focus()
  })
  nav.replaceWith(list)
  show(tabs.find((t) => t.id === `tab-${nav.dataset.tab}`) ?? tabs[0])

  // ---- Saving ----

  let queue = Promise.resolve() // one at a time, so that the last change wins
  for (const form of document.querySelectorAll('form[data-auto]')) {
    const controls = [...form.querySelectorAll('input[type=checkbox], select')]
    const read = () => controls.map((c) => (c.type === 'checkbox' ? c.checked : c.value))
    const post = () => fetch(form.getAttribute('action'), {
      method: 'POST', body: new URLSearchParams(new FormData(form)), headers: { Accept: 'text/plain' }, keepalive: true,
    })
    let saved = read()
    let timer

    const save = () => {
      clearTimeout(timer)
      timer = undefined
      queue = queue.then(async () => {
        const now = read()
        if (String(now) === String(saved)) return
        let problem = "Can't reach Shelfcat, so that wasn't saved."
        try {
          const r = await post()
          const text = (await r.text()).trim()
          if (r.ok) {
            saved = now
            // Tells Shelfcat what this page showed, so that it knows what changed.
            const was = form.elements.namedItem('was')
            if (was) was.value = controls.filter((c, i) => now[i] === true).map((c) => c.name).join(' ')
            say(text)
            return
          }
          problem = text
        } catch {}
        say(problem, true)
        if (String(read()) !== String(now)) return // changed again since
        controls.forEach((c, i) => {
          if (c.type === 'checkbox') c.checked = saved[i]
          else c.value = saved[i]
        })
      })
    }
    form.addEventListener('change', (e) => {
      clearTimeout(timer)
      // Arrow keys go through a list one by one, so wait for them to stop.
      timer = setTimeout(save, e.target.tagName === 'SELECT' ? 500 : 0)
    })
    form.addEventListener('submit', (e) => { // pressing Enter
      e.preventDefault()
      save()
    })
    window.addEventListener('pagehide', () => {
      if (timer === undefined) return
      clearTimeout(timer)
      timer = undefined
      post().catch(() => {})
    })
  }
  // Coming back with the Back button may show old choices.
  window.addEventListener('pageshow', (e) => { if (e.persisted) location.reload() })
})()
