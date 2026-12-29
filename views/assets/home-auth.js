(() => {
  const sheet = document.getElementById('home-auth');
  if (!sheet?.showModal) return;

  const content = sheet.querySelector('[data-auth-content]');
  let opener;

  function clearForm() {
    content.querySelector('form')?.reset();
    content.replaceChildren();
  }

  function show(mode) {
    const template = document.getElementById('auth-' + mode);
    clearForm();
    content.append(template.content.cloneNode(true));
    // The template was inert when dashboard.js initialized the page's POST forms.
    window.attachPortalJWTInputs?.();
    const title = content.querySelector('h1');
    sheet.setAttribute('aria-labelledby', title.id);
    if (!sheet.open) sheet.showModal();
    sheet.scrollTop = 0;
    // Avoid opening the on-screen keyboard over the dialog on touch screens.
    title.tabIndex = -1;
    const focus = matchMedia('(pointer: coarse)').matches ? title : content.querySelector('input');
    focus.focus({ preventScroll: true });
  }

  document.addEventListener('click', event => {
    if (event.defaultPrevented || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    if (sheet.open && event.target.closest('#home-auth [data-auth-close], #home-auth .landing-brand')) {
      event.preventDefault();
      sheet.close();
      return;
    }
    const link = event.target.closest('a[data-auth]');
    if (!link) return;
    const mode = link.dataset.auth;
    if (mode !== 'login' && mode !== 'register') return;
    // A single history entry lets Back dismiss either form, even after switching.
    const state = { ...history.state, homeAuth: mode };
    if (sheet.open) {
      history.replaceState(state, '');
    } else {
      opener = link;
      history.pushState(state, '');
    }
    event.preventDefault();
    show(mode);
  });

  sheet.addEventListener('click', event => {
    if (event.target !== sheet) return;
    const box = sheet.getBoundingClientRect();
    if (event.clientX < box.left || event.clientX > box.right ||
        event.clientY < box.top || event.clientY > box.bottom) sheet.close();
  });

  sheet.addEventListener('close', () => {
    if (sheet.open) return;
    clearForm();
    opener?.focus({ preventScroll: true });
    opener = null;
    if (history.state?.homeAuth) history.back();
  });

  function syncDialog() {
    const mode = history.state?.homeAuth;
    if (mode === 'login' || mode === 'register') {
      // A late pageshow must not replace a form the visitor is already filling.
      if (!sheet.open || !content.hasChildNodes()) show(mode);
    } else if (sheet.open) sheet.close();
  }

  window.addEventListener('popstate', syncDialog);
  window.addEventListener('pagehide', clearForm);
  window.addEventListener('pageshow', syncDialog);
})();
