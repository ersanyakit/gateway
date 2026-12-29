(() => {
  const search = document.getElementById('faqSearch');
  if (!search) return;
  const empty = document.getElementById('faq-empty');
  const count = document.querySelector('.faq-count');
  const filters = document.querySelectorAll('[data-faq-filter]');
  const guides = document.querySelectorAll('[data-guide]');
  const tr = document.documentElement.lang === 'tr';
  const normalize = text => text.toLowerCase().normalize('NFD')
    .replace(/ı/g, 'i').replace(/[\p{M}\p{P}\s]/gu, '');
  const questions = Array.from(document.querySelectorAll('#faq-answers details'),
    item => ({ item, text: normalize(item.textContent) }));
  let topic = 'popular';

  function filterQuestions() {
    const query = normalize(search.value);
    const selected = query ? 'all' : topic;
    filters.forEach(button => button.setAttribute('aria-pressed', button.dataset.faqFilter === selected));
    let matches = 0;
    for (const { item, text } of questions) {
      const inTopic = selected === 'all' || (selected === 'popular'
        ? item.hasAttribute('data-popular') : item.dataset.topic === selected);
      item.hidden = !inTopic || !text.includes(query);
      if (!item.hidden) matches++;
    }
    empty.hidden = matches !== 0;
    count.hidden = !query;
    count.textContent = query ? (tr ? matches + ' sonuç' : matches + (matches === 1 ? ' result' : ' results')) : '';
  }

  function selectTopic(value) {
    topic = value;
    search.value = '';
    filterQuestions();
  }

  function showGuide(id) {
    guides.forEach(button => {
      const panel = document.getElementById(button.getAttribute('aria-controls'));
      panel.hidden = panel.id !== id;
      button.setAttribute('aria-pressed', !panel.hidden);
    });
  }

  function followHash() {
    const current = location.hash.startsWith('#faq-') ? '#sss'
      : location.hash.startsWith('#guide-') ? '#entegrasyon' : location.hash;
    document.querySelectorAll('#home-nav a[href^="#"], .home-explore a').forEach(link => {
      if (link.hash === current) link.setAttribute('aria-current', 'location');
      else link.removeAttribute('aria-current');
    });
    const target = document.getElementById(location.hash.slice(1));
    if (target?.matches('#faq-answers details')) {
      selectTopic(target.dataset.topic);
      target.open = true;
      target.querySelector('summary').focus({ preventScroll: true });
    } else if (target?.matches('.guide-content article')) {
      showGuide(target.id);
    } else {
      return;
    }
    target.scrollIntoView({ block: 'start' });
  }

  search.addEventListener('input', filterQuestions);
  filters.forEach(button => button.addEventListener('click', () => selectTopic(button.dataset.faqFilter)));
  empty.querySelector('button').addEventListener('click', () => {
    selectTopic(topic);
    search.focus();
  });
  guides.forEach(button => button.addEventListener('click', () => showGuide(button.getAttribute('aria-controls'))));
  window.addEventListener('hashchange', followHash);
  // Following the current fragment again does not trigger hashchange.
  document.querySelectorAll('a[href^="#faq-"], a[href^="#guide-"]').forEach(link => {
    link.addEventListener('click', event => {
      if (link.hash === location.hash && !event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey) followHash();
    });
  });

  document.querySelectorAll('.faq-search, .faq-filters, .guide-choices').forEach(el => { el.hidden = false; });
  showGuide('guide-link');
  filterQuestions();
  followHash();
})();

// The sample never contacts a payment endpoint or opens a wallet.
(() => {
  const demo = document.getElementById('payment-demo');
  const form = document.getElementById('demo-form');
  const receipt = document.getElementById('demo-receipt');
  const chooseNetwork = () => {
    receipt.hidden = true;
    form.hidden = false;
  };
  if (demo?.showModal) {
    document.querySelectorAll('[data-demo-open]').forEach(button => {
      button.hidden = false;
      button.addEventListener('click', () => {
        chooseNetwork();
        demo.showModal();
      });
    });
    demo.querySelector('[data-demo-close]').addEventListener('click', () => demo.close());
    form.addEventListener('submit', event => {
      event.preventDefault();
      document.getElementById('demo-network').textContent = form.elements.network.value;
      form.hidden = true;
      receipt.hidden = false;
      receipt.querySelector('h3').focus();
    });
    demo.querySelector('[data-demo-reset]').addEventListener('click', () => {
      chooseNetwork();
      form.querySelector(':checked').focus();
    });
  }

})();

// Shared navigation on the landing page and the public product pages.
(() => {
  const menu = document.getElementById('home-nav');
  if (!menu) return;
  const toggle = document.querySelector('.home-nav-toggle');
  const language = document.querySelector('.landing-language');
  const themes = document.querySelectorAll('.landing-theme, .mobile-theme');
  const groups = menu.querySelectorAll('.nav-group');
  const mobile = window.matchMedia('(max-width: 1023px)');
  const languages = document.querySelectorAll('a[hreflang]');
  const syncLanguageLinks = () => languages.forEach(link => { link.hash = location.hash; });
  window.addEventListener('hashchange', syncLanguageLinks);
  syncLanguageLinks();
  document.querySelectorAll('.home-nav a, .footer-grid nav a').forEach(link => {
    if (!link.hash && link.pathname === location.pathname) link.setAttribute('aria-current', 'page');
  });
  function changeTheme(night) {
    document.body.classList.toggle('night', night);
    themes.forEach(button => button.setAttribute('aria-pressed', String(night)));
  }
  try { changeTheme(localStorage.getItem('gateway.home.theme') === 'night'); }
  catch { changeTheme(false); }
  function toggleTheme() {
    const night = !document.body.classList.contains('night');
    changeTheme(night);
    try { localStorage.setItem('gateway.home.theme', night ? 'night' : 'day'); } catch {}
  }
  themes.forEach(button => {
    button.hidden = false;
    button.addEventListener('click', toggleTheme);
  });
  language.addEventListener('focusout', event => {
    if (event.relatedTarget && !language.contains(event.relatedTarget)) language.open = false;
  });
  let hoverTimer;
  function close() {
    clearTimeout(hoverTimer);
    groups.forEach(group => { group.open = false; });
    menu.classList.remove('is-open');
    toggle.setAttribute('aria-expanded', 'false');
  }
  mobile.addEventListener('change', close);
  groups.forEach(group => {
    group.addEventListener('focusout', event => {
      if (!mobile.matches && event.relatedTarget && !group.contains(event.relatedTarget)) group.open = false;
    });
    group.addEventListener('pointerenter', event => {
      if (mobile.matches || event.pointerType !== 'mouse') return;
      clearTimeout(hoverTimer);
      hoverTimer = setTimeout(() => {
        if (group.open || language.open || menu.querySelector('.nav-panel :focus-visible')) return;
        group.open = true;
      }, 160);
    });
    group.addEventListener('pointerleave', event => {
      if (mobile.matches || event.pointerType !== 'mouse') return;
      clearTimeout(hoverTimer);
      hoverTimer = setTimeout(() => {
        if (!group.querySelector(':focus-visible')) group.open = false;
      }, 160);
    });
    group.addEventListener('click', () => clearTimeout(hoverTimer));
  });
  menu.addEventListener('focusout', event => {
    if (event.relatedTarget && !menu.contains(event.relatedTarget) && event.relatedTarget !== toggle) close();
  });
  toggle.hidden = false;
  toggle.addEventListener('click', () => {
    const open = menu.classList.toggle('is-open');
    toggle.setAttribute('aria-expanded', open);
    if (open) {
      menu.scrollTop = 0;
      menu.querySelector('summary').focus({ preventScroll: true });
    } else close();
  });
  document.addEventListener('click', event => {
    if (!toggle.contains(event.target) && (!menu.contains(event.target) || event.target.closest('a'))) close();
    if (!language.contains(event.target)) language.open = false;
  });
  document.addEventListener('keydown', event => {
    if (event.key !== 'Escape') return;
    const group = menu.querySelector('.nav-group[open]');
    if (language.open) {
      language.open = false;
      language.querySelector('summary').focus();
    } else if (group) {
      group.open = false;
      group.querySelector('summary').focus();
    } else if (menu.classList.contains('is-open')) {
      close();
      toggle.focus();
    }
  });
})();
