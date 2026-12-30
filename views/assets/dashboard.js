document.addEventListener('DOMContentLoaded', function () {
  document.addEventListener('click', handleTestWebhookClick);
  document.addEventListener('click', handleRotateAPISecretClick);
  document.addEventListener('click', handleCopyClick);
  document.addEventListener('click', handlePaymentTableClick);
  document.addEventListener('keydown', function (event) {
    if (event.key !== 'Escape') return;
    var filter = document.querySelector('.payment-filter[open]');
    if (filter) {
      filter.open = false;
      filter.querySelector('summary').focus();
    }
  });
  document.addEventListener('click', handleGenerateSecretClick);
  initMerchantWorkspace();
  initMerchantFastNavigation();
  initAdminLive();
});

function initMerchantWorkspace() {
  document.querySelectorAll('[data-merchant-live], [data-admin-live], [data-dashboard-modal]').forEach(function (region) {
    region._serverHTML = region.innerHTML;
  });
  initPortalJWTProtection();
  initPaymentLinkTypeToggle();
  initNotificationModeToggle();
  initPaymentLinkWizard();
  initMerchantProductEditModal();
  initDashboardModals();
  initMerchantProductsTabs();
  initAdminRichSelects();
  initAdminDataTables();
  initRecoverFundsBalance();
  initMerchantWithdrawalBalance();
  initMerchantChainVisibility();
  initPanelTree();
  initMerchantRescanFeedback();
}

function initMerchantFastNavigation() {
  if (!document.body.classList.contains('merchant-shell-body')) return;
  // Keep enrollment secrets and recovery codes out of navigation snapshots and prefetches.
  if (document.querySelector('[data-merchant-security]')) {
    if (document.querySelector('[data-security-private]')) {
      window.addEventListener('pagehide', function () {
        document.querySelector('[data-security-private]')?.replaceChildren();
      });
      window.addEventListener('pageshow', function (event) {
        if (event.persisted) window.location.replace(window.location.pathname);
      });
    }
    return;
  }
  if (document.documentElement.getAttribute('data-merchant-fast-nav-ready') === 'true') return;
  document.documentElement.setAttribute('data-merchant-fast-nav-ready', 'true');

  var cache = new Map();
  var cacheTTL = 10000;
  var navigationSequence = 0;

  function routeURL(anchor) {
    if (!anchor || !anchor.href || anchor.target || anchor.hasAttribute('download')) return null;
    var url;
    try {
      url = new URL(anchor.href, window.location.href);
    } catch (error) {
      return null;
    }
    if (url.origin !== window.location.origin) return null;
    if (url.pathname === '/merchant/dashboard/settings/security') return null;
    if (!/^\/merchant\/(?:dashboard(?:\/|$)|domains\/?$)/.test(url.pathname)) return null;
    return url;
  }

  function loadRoute(url) {
    var key = url.pathname + url.search;
    var cached = cache.get(key);
    if (cached && Date.now() - cached.createdAt < cacheTTL) {
      return cached.promise;
    }

    var promise = fetch(key, {
      method: 'GET',
      credentials: 'same-origin',
      cache: 'no-store',
      headers: {
        'Accept': 'text/html',
        'X-Merchant-Navigation': 'partial',
      },
    }).then(function (response) {
      if (!response.ok) throw new Error('Route yüklenemedi: HTTP ' + response.status);
      return response.text();
    }).catch(function (error) {
      cache.delete(key);
      throw error;
    });

    cache.set(key, { createdAt: Date.now(), promise: promise });
    if (cache.size > 12) {
      cache.delete(cache.keys().next().value);
    }
    return promise;
  }

  function markPending(anchor) {
    document.body.setAttribute('data-merchant-route-loading', 'true');
    if (!anchor || !anchor.classList.contains('dash-tab')) return;
    document.querySelectorAll('.merchant-dashboard-tabs .dash-tab[aria-current="page"]').forEach(function (tab) {
      tab.removeAttribute('aria-current');
    });
    anchor.setAttribute('aria-current', 'page');
  }

  function finishPending() {
    document.body.removeAttribute('data-merchant-route-loading');
    resumeLive();
  }

  function renderRoute(url, html, pushHistory) {
    var parsed = new DOMParser().parseFromString(html, 'text/html');
    var incoming = parsed.querySelector('.merchant-workbench');
    var current = document.querySelector('.merchant-workbench');
    if (!incoming || !current || incoming.dataset.merchantId !== current.dataset.merchantId) throw new Error('Merchant workspace bulunamadı.');

    document.body.classList.remove('merchant-modal-open');
    current.querySelector('[data-withdrawal-form]')?.cancelAddressCheck?.();
    current.querySelectorAll('.adm-wrap.kewl-grid').forEach(function (grid) {
      if (typeof grid._adminGridCleanup === 'function') grid._adminGridCleanup();
    });
    document.querySelectorAll('.admin-rich-menu[data-floating="true"]').forEach(function (menu) {
      menu.remove();
    });
    // Keep the menu mounted. Replacing the link under the pointer cuts its
    // press animation short and makes the route change look like a stutter.
    var tree = current.querySelector(':scope > .panel-tree');
    var nextTree = incoming.querySelector(':scope > .panel-tree');
    if (tree && nextTree && tree.syncTree && tree.syncTree(nextTree)) {
      while (tree.nextSibling) tree.nextSibling.remove();
      while (nextTree.nextSibling) current.appendChild(nextTree.nextSibling);
    } else {
      tree?.disposeTree?.();
      current.replaceWith(incoming);
    }
    if (parsed.title) document.title = parsed.title;
    if (pushHistory) {
      window.history.pushState({ merchantRoute: true }, '', url.pathname + url.search + url.hash);
    }
    initMerchantWorkspace();
    window.scrollTo({ top: 0, left: 0, behavior: 'auto' });
    document.dispatchEvent(new CustomEvent('merchant:route-ready', {
      detail: { url: url.pathname + url.search },
    }));
  }

  function navigate(url, anchor, pushHistory) {
    var sequence = ++navigationSequence;
    markPending(anchor);
    return loadRoute(url).then(function (html) {
      if (sequence !== navigationSequence) return;
      renderRoute(url, html, pushHistory);
      finishPending();
    }).catch(function () {
      if (sequence !== navigationSequence) return;
      finishPending();
      if (pushHistory) {
        window.location.assign(url.href);
      } else {
        window.location.reload();
      }
    });
  }

  function prefetchFromEvent(event) {
    var anchor = event.target.closest('a');
    var url = routeURL(anchor);
    if (url) loadRoute(url).catch(function () {});
  }

  document.addEventListener('pointerover', prefetchFromEvent, { passive: true });
  document.addEventListener('focusin', prefetchFromEvent);
  document.addEventListener('click', function (event) {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    var anchor = event.target.closest('a');
    var url = routeURL(anchor);
    if (!url) return;
    if (url.pathname === window.location.pathname && url.search === window.location.search && !url.hash) return;
    event.preventDefault();
    navigate(url, anchor, true);
  });
  window.addEventListener('popstate', function () {
    var url = new URL(window.location.href);
    if (!/^\/merchant\/(?:dashboard(?:\/|$)|domains\/?$)/.test(url.pathname)) {
      window.location.reload();
      return;
    }
    navigate(url, null, false);
  });

  var resumeLive = watchDashboardLive('/merchant/live', 'merchant.connected', function () {
    if (!document.querySelector('[data-merchant-live]')) return;
    var sequence = navigationSequence;
    return loadRoute(new URL(window.location.href)).then(function (html) {
      if (sequence !== navigationSequence || document.hidden) return false;
      var incoming = new DOMParser().parseFromString(html, 'text/html').querySelector('.merchant-workbench');
      var current = document.querySelector('.merchant-workbench');
      if (!incoming || incoming.dataset.merchantId !== current.dataset.merchantId) {
        // Session expired or the account changed in a different tab.
        window.location.reload();
        return;
      }
      refreshMerchantWorkspace(current, incoming);
    });
  }, function () { cache.clear(); });
}

function initAdminLive() {
  var region = document.querySelector('[data-admin-live]');
  if (!region) return;
  var merchantID = region.dataset.adminLive;
  var socketPath = '/admin/live' + (merchantID ? '?merchant_id=' + encodeURIComponent(merchantID) : '');
  watchDashboardLive(socketPath, 'admin.connected', function () {
    var path = window.location.pathname + window.location.search;
    return fetch(path, {
      credentials: 'same-origin',
      cache: 'no-store',
      headers: { 'Accept': 'text/html', 'X-Admin-Live': '1' },
    }).then(function (response) {
      if (response.redirected || response.status === 401 || response.status === 403) {
        window.location.reload();
        return;
      }
      if (!response.ok) throw new Error('Admin paneli yüklenemedi: HTTP ' + response.status);
      return response.text();
    }).then(function (html) {
      if (!html) return;
      if (document.hidden || path !== window.location.pathname + window.location.search) return false;
      var parsed = new DOMParser().parseFromString(html, 'text/html');
      var next = parsed.querySelector('[data-admin-live]');
      if (!next || next.dataset.adminLive !== merchantID ||
          next.querySelector('table[data-admin-table]').id !== region.querySelector('table[data-admin-table]').id) return;
      if (next.closest('[data-admin-user]').dataset.adminUser !== region.closest('[data-admin-user]').dataset.adminUser) {
        window.location.reload();
        return;
      }
      var stats = document.querySelectorAll('[data-admin-live-stats]');
      var updates = parsed.querySelectorAll('[data-admin-live-stats]');
      if (stats.length !== updates.length) return;
      var serverHTML = next.innerHTML;
      stats.forEach(function (item, index) { patchLiveChildren(item, updates[index]); });
      if (region._serverHTML !== serverHTML) {
        // New withdrawal actions need a token. Keyed pending rows keep their
        // original input, including any unsent rejection reason.
        attachPortalJWTInputs(next);
        refreshLiveTablePanel(region, next);
        region._serverHTML = serverHTML;
      }
    });
  });
}

// Notifications carry no account data. Fetch the authorized view again and
// coalesce changes while a request, navigation or background tab blocks updates.
function watchDashboardLive(socketPath, connectedEvent, refresh, invalidate) {
  var liveTimer = 0;
  var liveBusy = false;
  var livePending = false;
  var liveLast = 0;
  var liveRetry = 0;

  function scheduleLiveRefresh() {
    livePending = true;
    if (invalidate) invalidate();
    if (liveTimer || liveBusy || document.hidden || document.body.hasAttribute('data-merchant-route-loading')) return;
    liveTimer = window.setTimeout(refreshLiveRegions, Math.max(100, liveRetry, liveLast + 1000 - Date.now()));
  }

  function refreshLiveRegions() {
    liveTimer = 0;
    if (document.hidden || document.body.hasAttribute('data-merchant-route-loading')) return;
    livePending = false;
    liveLast = Date.now();
    liveBusy = true;
    Promise.resolve().then(refresh).then(function (applied) {
      if (applied === false) livePending = true;
      liveRetry = 0;
    }).catch(function () {
      livePending = true;
      liveRetry = Math.min(30000, liveRetry * 2 || 1000);
    }).finally(function () {
      liveBusy = false;
      if (livePending) scheduleLiveRefresh();
    });
  }

  function connectLive(attempt) {
    var socket;
    function retry() {
      window.setTimeout(connectLive, Math.min(30000, 1000 * Math.pow(2, attempt)), attempt + 1);
    }
    try {
      socket = new WebSocket((window.location.protocol === 'https:' ? 'wss://' : 'ws://') + window.location.host + socketPath);
    } catch (error) {
      retry();
      return;
    }
    socket.addEventListener('message', function (event) {
      var payload;
      try { payload = JSON.parse(event.data); } catch (error) { return; }
      if (payload.event === connectedEvent) attempt = 0;
      if (payload.event === connectedEvent || payload.event === 'payments.changed') scheduleLiveRefresh();
    });
    socket.addEventListener('close', retry);
  }

  document.addEventListener('visibilitychange', function () {
    if (!document.hidden) scheduleLiveRefresh();
  });
  if (socketPath === '/merchant/live') {
    document.addEventListener('click', event => {
      if (event.target.closest('[data-refresh-withdrawals]')) scheduleLiveRefresh();
    });
  }
  window.addEventListener('online', scheduleLiveRefresh);
  window.addEventListener('pageshow', function (event) {
    if (event.persisted) scheduleLiveRefresh();
  });
  if ('WebSocket' in window) connectLive(0);
  return function resumeLive() {
    if (livePending) scheduleLiveRefresh();
  };
}

function setPaymentExpanded(row, expanded) {
  row.querySelector('.payment-disclosure').setAttribute('aria-expanded', String(expanded));
  row.nextElementSibling.hidden = !expanded;
}

function handlePaymentTableClick(event) {
  var filter = document.querySelector('.payment-filter[open]');
  if (filter && (!filter.contains(event.target) || event.target.closest('a'))) filter.open = false;
  var row = event.target.closest('[data-payment-key]');
  if (!row || event.target.closest('a, input')) return;
  var selection = window.getSelection();
  if (!event.target.closest('button') && selection && !selection.isCollapsed && selection.containsNode(row, true)) return;
  setPaymentExpanded(row, row.nextElementSibling.hidden);
}

function refreshPaymentRows(body, incoming) {
  // Match open details by payment, even if a new row arrives at the top.
  var expanded = new Set(Array.from(body.querySelectorAll('[data-payment-key]'))
    .filter(row => !row.nextElementSibling.hidden).map(row => row.dataset.paymentKey));
  var focused = document.activeElement.closest('[data-payment-key]')?.dataset.paymentKey;
  patchLiveChildren(body, incoming);
  enhanceAdminGridRows(body.parentNode, Array.from(body.rows), false);
  body.querySelectorAll('[data-payment-key]').forEach(function (row) {
    if (expanded.has(row.dataset.paymentKey)) setPaymentExpanded(row, true);
    if (focused === row.dataset.paymentKey) row.querySelector('.payment-disclosure').focus({preventScroll: true});
  });
}

function refreshMerchantWorkspace(current, incoming) {
  var regions = current.querySelectorAll('[data-merchant-live]');
  var updates = incoming.querySelectorAll('[data-merchant-live]');
  if (regions.length !== updates.length) return;
  regions.forEach(function (region, i) {
    var next = updates[i];
    var html = next.innerHTML;
    if (region._serverHTML === html) return;
    switch (region.dataset.merchantLive) {
      case 'withdrawal':
        refreshWithdrawal(region, next);
        break;
      case 'payments':
        refreshPaymentRows(region, next);
        break;
      case 'grid':
        refreshLiveTablePanel(region, next);
        break;
      case 'settings':
        if (region.querySelector('[data-settings-dirty]')) return;
        region.replaceChildren(...next.childNodes);
        initMerchantChainVisibility();
        break;
      case 'domains':
        // Keep local test results and one-time secrets with their own domain.
        next.querySelectorAll('[data-domain-id]').forEach(function (card) {
          var previous = region.querySelector('[data-domain-id="' + card.dataset.domainId + '"]');
          if (!previous) return;
          card.querySelector('details').open = previous.querySelector('details').open;
          card.querySelectorAll('.merchant-secret-result, .merchant-webhook-result').forEach(function (slot) {
            slot.replaceWith(previous.querySelector('#' + slot.id));
          });
        });
        region.replaceChildren(...next.childNodes);
        break;
      default:
        patchLiveChildren(region, next);
        if (region.tagName === 'TBODY') enhanceAdminGridRows(region.parentNode, Array.from(region.rows), false);
    }
    region._serverHTML = html;
  });

  var newForms = false;
  incoming.querySelectorAll('[data-dashboard-modal]').forEach(function (next) {
    var name = next.dataset.dashboardModal;
    var modal = current.querySelector('[data-dashboard-modal="' + name + '"]');
    var html = next.innerHTML;
    if (modal && modal._serverHTML === html) return;
    if (modal && modal.querySelector('form') && !name.startsWith('domain-edit-')) {
      // Keep partially completed invoice and product forms intact.
      next.querySelectorAll('select[name="domain_id"]').forEach(function (select) {
        var field = modal.querySelector('select[name="domain_id"]');
        var value = field.value;
        field.disabled = select.disabled;
        field.required = select.required;
        field.name = select.name;
        patchLiveChildren(field, select);
        field.value = value;
        if (field.selectedIndex < 0) field.selectedIndex = 0;
        field.dispatchEvent(new Event('change'));
      });
      modal._serverHTML = html;
      return;
    }
    if (modal && modal.dataset.open === 'true') return;
    next._serverHTML = html;
    if (modal) modal.replaceWith(next);
    else current.querySelector('#domain-create').parentNode.appendChild(next);
    newForms = true;
  });
  incoming.querySelectorAll('.merchant-section-actions [data-open-dashboard-modal]').forEach(function (button) {
    var existing = current.querySelector('[data-open-dashboard-modal="' + button.dataset.openDashboardModal + '"]');
    if (existing) existing.disabled = button.disabled;
  });
  if (newForms) {
    initNotificationModeToggle();
    initPaymentLinkTypeToggle();
    initPaymentLinkWizard();
    initAdminRichSelects();
  }
  attachPortalJWTInputs();
}

function refreshLiveTablePanel(region, next) {
  var table = region.querySelector('table[data-admin-table]');
  var incoming = next.querySelector('table[data-admin-table]');
  if (!table || !incoming) {
    if (table) table.closest('.adm-wrap')._adminGridCleanup?.();
    region.replaceChildren(...next.childNodes);
    initAdminDataTables();
  } else {
    var count = region.querySelector('.admin-data-count');
    var newCount = next.querySelector('.admin-data-count');
    if (newCount.hasAttribute('data-total')) count.dataset.total = newCount.dataset.total;
    else patchLiveChildren(count, newCount);
    var badge = region.querySelector('.merchant-toolbar-badge');
    if (badge) patchLiveChildren(badge, next.querySelector('.merchant-toolbar-badge'));
    refreshMerchantGrid(table, incoming);
    var pager = region.querySelector('.merchant-panel-pagination, [data-admin-pagination]');
    var nextPager = next.querySelector('.merchant-panel-pagination, [data-admin-pagination]');
    if (pager && nextPager) {
      patchLiveChildren(pager, nextPager);
    } else if (pager || nextPager) {
      var wrap = table.closest('.adm-wrap');
      if (pager) pager.remove();
      if (nextPager) wrap.after(nextPager);
      wrap.classList.remove('has-grid-pagination');
    }
    var grid = table.closest('.adm-wrap');
    grid.removeAttribute('data-grid-pagination-ready');
    enhanceAdminGridPagination(grid, table.id);
  }
  if (region.querySelector('[data-edit-product]')) initMerchantProductEditModal();
}

// Makes current's children match incoming's while keeping every node that did
// not change, so images, scroll position and focus stay where they are.
function patchLiveChildren(current, incoming) {
  var from = Array.from(current.childNodes);
  var to = Array.from(incoming.childNodes);
  to.forEach(function (next, index) {
    var node = from[index];
    if (!node) {
      current.appendChild(next);
    } else if (node.nodeName !== next.nodeName) {
      node.replaceWith(next);
    } else if (node.nodeType !== Node.ELEMENT_NODE) {
      if (node.nodeValue !== next.nodeValue) node.nodeValue = next.nodeValue;
    } else if (!node.isEqualNode(next)) {
      Array.from(node.attributes).forEach(function (attribute) {
        if (!next.hasAttribute(attribute.name)) node.removeAttribute(attribute.name);
      });
      Array.from(next.attributes).forEach(function (attribute) {
        if (node.getAttribute(attribute.name) !== attribute.value) node.setAttribute(attribute.name, attribute.value);
      });
      patchLiveChildren(node, next);
    }
  });
  from.slice(to.length).forEach(function (node) { node.remove(); });
}

function handleTestWebhookClick(event) {
  var btn = event.target.closest('[data-test-webhook]');
  if (!btn) return;

	var domainID = btn.getAttribute('data-test-webhook');
	var notificationMode = btn.getAttribute('data-notification-mode') || 'webhook';
  var resultEl = document.getElementById('webhook-result-' + domainID);
  if (!resultEl) return;

  btn.disabled = true;
  btn.textContent = 'Gönderiliyor...';
  resultEl.className = 'mt-2 rounded-2xl border p-3 text-xs font-semibold';
  resultEl.textContent = '';

  fetch('/merchant/domains/' + domainID + '/test-webhook', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    credentials: 'same-origin',
  })
    .then(function (r) { return r.json(); })
    .then(function (data) {
      resultEl.classList.remove('hidden');
      if (data.success) {
        resultEl.classList.add('border-green-200', 'bg-green-50', 'text-green-800');
		resultEl.textContent = notificationMode === 'nats'
		  ? 'Test mesajı NATS üzerinden iletildi.'
		  : 'HTTP ' + data.status_code + ' - webhook başarıyla iletildi.';
      } else {
        resultEl.classList.add('border-red-200', 'bg-red-50', 'text-red-800');
        resultEl.textContent = data.error || ('HTTP ' + data.status_code);
        if (data.response) resultEl.textContent += ' - ' + data.response.slice(0, 200);
      }
    })
    .catch(function (err) {
      resultEl.classList.remove('hidden');
      resultEl.classList.add('border-red-200', 'bg-red-50', 'text-red-800');
      resultEl.textContent = 'İstek başarısız: ' + err.message;
    })
    .finally(function () {
      btn.disabled = false;
		btn.textContent = 'Test et';
	});
}

function initNotificationModeToggle() {
  document.querySelectorAll('[data-notification-mode]').forEach(function (select) {
    if (select._notificationReady) return;
    select._notificationReady = true;
    var form = select.closest('form') || document;
    var webhookPanel = form.querySelector('[data-notification-webhook]');
    var natsPanel = form.querySelector('[data-notification-nats]');
    if (!webhookPanel || !natsPanel) return;

    function setPanel(panel, active) {
      panel.hidden = !active;
      panel.querySelectorAll('input, select, textarea').forEach(function (input) {
        input.disabled = !active;
      });
    }

    function update() {
      var nats = select.value === 'nats';
      setPanel(webhookPanel, !nats);
      setPanel(natsPanel, nats);
      var webhookURL = webhookPanel.querySelector('[name="webhook_url"]');
      var webhookSecret = webhookPanel.querySelector('[name="webhook_secret"]');
      var natsURL = natsPanel.querySelector('[name="nats_url"]');
      if (webhookURL) webhookURL.required = !nats;
      if (webhookSecret) webhookSecret.required = !nats && !webhookSecret.getAttribute('placeholder');
      if (natsURL) natsURL.required = nats;
    }

    select.addEventListener('change', update);
    update();
  });
}

function handleRotateAPISecretClick(event) {
  var btn = event.target.closest('[data-rotate-api-secret]');
  if (!btn) return;

  var domainID = btn.getAttribute('data-rotate-api-secret');
  var confirmation = btn.getAttribute('data-rotate-confirm') || '';
  var resultEl = document.getElementById('api-secret-result-' + domainID);
  if (!domainID || !confirmation || !resultEl) return;

  if (!window.confirm('API anahtarı yenilendiğinde eski anahtar hemen geçersiz olacak. Devam edilsin mi?')) {
    return;
  }

  btn.disabled = true;
  var originalText = btn.textContent;
  btn.textContent = 'Yenileniyor…';
  resultEl.hidden = false;
  resultEl.className = 'merchant-secret-result';
  resultEl.textContent = 'Yeni anahtar isteniyor…';

  var body = new URLSearchParams();
  body.set('confirm_rotate', confirmation);

  fetch('/merchant/domains/' + domainID + '/rotate-api-secret', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/x-www-form-urlencoded',
      'X-Gateway-Rotate-Confirm': confirmation,
    },
    credentials: 'same-origin',
    body: body.toString(),
  })
    .then(function (response) {
      return response.json().then(function (data) {
        if (!response.ok) {
          throw new Error(data.error || data.message || 'Anahtar yenilenemedi.');
        }
        return data;
      });
    })
    .then(function (data) {
      var secret = data.api_secret || '';
      resultEl.textContent = '';
      var title = document.createElement('strong');
      title.textContent = 'Yeni API anahtarı';
      var copy = document.createElement('button');
      copy.className = 'merchant-row-button';
      copy.type = 'button';
      copy.setAttribute('data-copy-value', secret);
      copy.textContent = 'Anahtarı kopyala';
      var code = document.createElement('code');
      code.textContent = secret;
      var note = document.createElement('span');
      note.textContent = 'Bu anahtarı şimdi güvenli bir yere kaydedin. Bir daha gösterilmeyecek. Eski anahtar artık geçersiz.';
      resultEl.appendChild(title);
      resultEl.appendChild(copy);
      resultEl.appendChild(code);
      resultEl.appendChild(note);
    })
    .catch(function (err) {
      resultEl.classList.add('is-error');
      resultEl.textContent = err.message;
    })
    .finally(function () {
      btn.disabled = false;
      btn.textContent = originalText;
    });
}

async function handleCopyClick(event) {
  var button = event.target.closest('[data-copy-target], [data-copy-value]');
  if (!button) return;

  var value = button.getAttribute('data-copy-value') || '';
  var target = document.getElementById(button.getAttribute('data-copy-target'));
  if (!value && target) {
    value = target.innerText || target.value || '';
  }
  if (!value) {
    return;
  }
  var copied = false;
  try {
    await navigator.clipboard.writeText(value);
    copied = true;
  } catch {
    // Clipboard access can be blocked by the browser or a non-secure origin.
  }
  var label = button.querySelector('[data-copy-label]') || button;
  var originalText = button.getAttribute('data-copy-original-text');
  if (originalText === null) {
    originalText = label.textContent;
    button.setAttribute('data-copy-original-text', originalText);
  }
  label.textContent = copied ? 'Kopyalandı' : 'Kopyalanamadı';
  button.dataset.copyState = copied ? 'success' : 'error';
  clearTimeout(button._copyTimer);
  button._copyTimer = window.setTimeout(function () {
    if (button.getAttribute('data-copy-original-text') !== originalText) return;
    label.textContent = originalText;
    delete button.dataset.copyState;
  }, 1200);
}

function handleGenerateSecretClick(event) {
  var button = event.target.closest('[data-generate-secret]');
  if (!button) return;

  var input = document.getElementById(button.getAttribute('data-generate-secret'));
  if (!input) {
    return;
  }
  var bytes = new Uint8Array(32);
  if (window.crypto && window.crypto.getRandomValues) {
    window.crypto.getRandomValues(bytes);
  } else {
    for (var i = 0; i < bytes.length; i += 1) {
      bytes[i] = Math.floor(Math.random() * 256);
    }
  }
  input.value = Array.prototype.map.call(bytes, function (byte) {
    return byte.toString(16).padStart(2, '0');
  }).join('');
  input.focus();
}

function initPaymentLinkTypeToggle() {
  document.querySelectorAll('[data-payment-link-type]').forEach(function (select) {
    if (select._paymentReady) return;
    select._paymentReady = true;
    var form = select.closest('form') || document;
    var fixedFields = Array.prototype.slice.call(form.querySelectorAll('[data-payment-fixed-fields]'));
    var requiredInputs = Array.prototype.slice.call(form.querySelectorAll('[data-required-when-fixed]'));
    var x402Input = form.querySelector('[name="x402_enabled"]');
    var x402Toggle = form.querySelector('[data-x402-toggle]');
    var x402Help = form.querySelector('[data-x402-help]');

    function update() {
      var donation = select.value === 'donation';
      fixedFields.forEach(function (field) {
        field.classList.toggle('hidden', donation);
      });
      requiredInputs.forEach(function (input) {
        input.required = !donation;
        input.disabled = donation;
      });
      var currency = form.querySelector('#product_currency') || form.querySelector('[name="currency"]');
      if (currency) {
        currency.disabled = donation;
      }
      if (x402Input) {
        x402Input.disabled = donation;
        x402Input.setAttribute('aria-disabled', donation ? 'true' : 'false');
        if (donation) {
          x402Input.checked = false;
        }
      }
      if (x402Toggle) {
        x402Toggle.setAttribute('data-disabled', donation ? 'true' : 'false');
      }
      if (x402Help) {
        var copyAttribute = donation ? 'data-donation-copy' : 'data-fixed-copy';
        x402Help.textContent = x402Help.getAttribute(copyAttribute) || '';
      }
    }

    select.addEventListener('change', update);
    update();
  });
}

function initMerchantProductEditModal() {
  var form = document.querySelector('[data-product-edit-form]');
  if (!form) return;

  document.querySelectorAll('[data-edit-product]').forEach(function (button) {
    if (button._productEditReady) return;
    button._productEditReady = true;
    button.addEventListener('click', function () {
      var productID = compactText(button.getAttribute('data-edit-product') || '');
      if (!productID) return;
      form.action = '/merchant/products/' + encodeURIComponent(productID) + '/update';

      var values = {
        domain_id: button.getAttribute('data-product-domain-id') || '',
        name: button.getAttribute('data-product-name') || '',
        description: button.getAttribute('data-product-description') || '',
        logo_url: button.getAttribute('data-product-logo-url') || '',
        link_type: button.getAttribute('data-product-link-type') || 'fixed',
        language: button.getAttribute('data-product-language') || 'tr',
        amount: button.getAttribute('data-product-amount') || '',
        currency: button.getAttribute('data-product-currency') || 'USD',
        default_asset: button.getAttribute('data-product-default-asset') || '',
        success_url: button.getAttribute('data-product-success-url') || '',
        cancel_url: button.getAttribute('data-product-cancel-url') || '',
      };

      Object.keys(values).forEach(function (name) {
        var field = form.elements.namedItem(name);
        if (!field) return;
        field.value = values[name];
        if (field.tagName === 'SELECT') {
          field.dispatchEvent(new Event('change', { bubbles: true }));
        }
      });

      var x402 = form.elements.namedItem('x402_enabled');
      if (x402) {
        x402.checked = button.getAttribute('data-product-x402') === 'true';
      }
    });
  });
}

function initMerchantChainVisibility() {
  document.querySelectorAll('[data-chain-visibility-form]').forEach(function (form) {
    if (form.getAttribute('data-chain-visibility-ready') === 'true') return;
    form.setAttribute('data-chain-visibility-ready', 'true');

    var visibleList = form.querySelector('[data-chain-list="visible"]');
    var hiddenList = form.querySelector('[data-chain-list="hidden"]');
    var hiddenInput = form.querySelector('[data-hidden-chains-input]');
    var testnetToggle = form.querySelector('[data-hide-testnets]');
    var live = form.querySelector('[data-chain-live]');
    var revert = form.querySelector('[data-chain-revert]');
    var draggingCard = null;
    if (!visibleList || !hiddenList || !hiddenInput || !testnetToggle) return;

    function cards() {
      return Array.prototype.slice.call(form.querySelectorAll('[data-chain-card]'));
    }

    function isTrue(node, attribute) {
      return node.getAttribute(attribute) === 'true';
    }

    function isLocked(card) {
      return testnetToggle.checked && isTrue(card, 'data-chain-testnet');
    }

    var initialToggle = testnetToggle.checked;
    var initialCards = cards().map(function (card) {
      return { card: card, hidden: card.dataset.chainExplicitHidden };
    });

    function announce(message) {
      if (live) live.textContent = message;
    }

    function updateCounts() {
      ['visible', 'hidden'].forEach(function (name) {
        var list = name === 'visible' ? visibleList : hiddenList;
        var count = list.querySelectorAll('[data-chain-card]').length;
        var output = form.querySelector('[data-chain-count="' + name + '"]');
        var empty = list.querySelector('[data-chain-empty]');
        if (output) output.textContent = String(count);
        if (empty) empty.hidden = count !== 0;
      });
    }

    function serialize() {
      var dirty = testnetToggle.checked !== initialToggle || initialCards.some(function (item) {
        return item.card.dataset.chainExplicitHidden !== item.hidden;
      });
      form.toggleAttribute('data-settings-dirty', dirty);
      if (revert) revert.hidden = !dirty;
      hiddenInput.value = cards().filter(function (card) {
        return isTrue(card, 'data-chain-explicit-hidden');
      }).map(function (card) {
        return card.getAttribute('data-chain-key') || '';
      }).filter(Boolean).join(',');
      updateCounts();
    }

    function updateCard(card) {
      var explicitHidden = isTrue(card, 'data-chain-explicit-hidden');
      var locked = isLocked(card);
      var policyHidden = locked && !explicitHidden;
      var shouldHide = explicitHidden || policyHidden;
      var targetList = shouldHide ? hiddenList : visibleList;
      if (card.parentElement !== targetList) targetList.appendChild(card);

      card.setAttribute('data-chain-policy-hidden', policyHidden ? 'true' : 'false');
      card.setAttribute('draggable', locked ? 'false' : 'true');
      card.classList.toggle('is-policy-locked', locked);

      var state = card.querySelector('.merchant-chain-state');
      if (state) {
        state.classList.toggle('is-visible', !shouldHide);
        state.classList.toggle('is-hidden', shouldHide);
        state.textContent = locked ? 'Politika' : (shouldHide ? 'Gizli' : 'Görünür');
      }
      var button = card.querySelector('[data-chain-toggle]');
      if (button) {
        button.disabled = locked;
        button.textContent = locked ? 'Kilitli' : (shouldHide ? 'Göster' : 'Gizle');
        button.setAttribute('aria-label', (shouldHide ? 'Göster: ' : 'Gizle: ') + (card.getAttribute('data-chain') || 'ağ'));
      }
    }

    function move(card, toHidden, shouldAnnounce) {
      if (!card) return;
      var chain = card.getAttribute('data-chain') || 'Ağ';
      if (!toHidden && isLocked(card)) {
        announce(chain + ' testnet politikası nedeniyle kilitli. Önce testnet filtresini kapatın.');
        return;
      }
      card.setAttribute('data-chain-explicit-hidden', toHidden ? 'true' : 'false');
      updateCard(card);
      serialize();
      if (shouldAnnounce) {
        announce(chain + (toHidden ? ' gizli ağlara taşındı.' : ' görünür ağlara taşındı.'));
      }
      card.focus({ preventScroll: true });
    }

    cards().forEach(function (card) {
      updateCard(card);
      var button = card.querySelector('[data-chain-toggle]');
      if (button) {
        button.addEventListener('click', function () {
          move(card, card.parentElement === visibleList, true);
        });
      }
      card.addEventListener('keydown', function (event) {
        if (!event.altKey || (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight')) return;
        event.preventDefault();
        move(card, event.key === 'ArrowRight', true);
      });
      card.addEventListener('dragstart', function (event) {
        if (isLocked(card)) {
          event.preventDefault();
          announce('Testnet politikasıyla kilitli ağ taşınamaz.');
          return;
        }
        draggingCard = card;
        card.classList.add('is-dragging');
        event.dataTransfer.effectAllowed = 'move';
        event.dataTransfer.setData('text/plain', card.getAttribute('data-chain-key') || '');
      });
      card.addEventListener('dragend', function () {
        draggingCard = null;
        card.classList.remove('is-dragging');
        form.querySelectorAll('[data-chain-zone]').forEach(function (zone) {
          zone.classList.remove('is-drag-over');
        });
      });
    });

    form.querySelectorAll('[data-chain-zone]').forEach(function (zone) {
      zone.addEventListener('dragover', function (event) {
        if (!draggingCard) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = 'move';
        zone.classList.add('is-drag-over');
      });
      zone.addEventListener('dragleave', function (event) {
        if (!zone.contains(event.relatedTarget)) zone.classList.remove('is-drag-over');
      });
      zone.addEventListener('drop', function (event) {
        event.preventDefault();
        zone.classList.remove('is-drag-over');
        move(draggingCard, zone.getAttribute('data-chain-zone') === 'hidden', true);
      });
    });

    testnetToggle.addEventListener('change', function () {
      cards().forEach(updateCard);
      serialize();
      announce(testnetToggle.checked ? 'Test ağları gizlendi.' : 'Test ağı filtresi kapatıldı.');
    });
    if (revert) revert.addEventListener('click', function () {
      testnetToggle.checked = initialToggle;
      initialCards.forEach(function (item) {
        item.card.dataset.chainExplicitHidden = item.hidden;
        updateCard(item.card);
        item.card.parentElement.appendChild(item.card);
      });
      serialize();
      testnetToggle.focus({preventScroll:true});
      announce('Kaydedilmemiş değişiklikler geri alındı.');
    });
    form.addEventListener('submit', serialize);
    serialize();
  });
}

function initPaymentLinkWizard() {
  document.querySelectorAll('[data-payment-link-wizard]').forEach(function (form) {
    if (form.getAttribute('data-payment-wizard-ready') === 'true') return;
    form.setAttribute('data-payment-wizard-ready', 'true');

    var steps = Array.prototype.slice.call(form.querySelectorAll('[data-payment-wizard-step]'));
    var panels = Array.prototype.slice.call(form.querySelectorAll('[data-payment-wizard-panel]'));
    var prev = form.querySelector('[data-payment-wizard-prev]');
    var next = form.querySelector('[data-payment-wizard-next]');
    var submit = form.querySelector('[data-payment-wizard-submit]');
    var active = 0;

    function clamp(index) {
      return Math.max(0, Math.min(panels.length - 1, index));
    }

    function parseStep(value) {
      var parsed = parseInt(value, 10);
      return Number.isFinite(parsed) ? clamp(parsed) : 0;
    }

    function focusPanel(index) {
      var panel = panels[index];
      if (!panel) return;
      var target = panel.querySelector('input:not([type="hidden"]):not(:disabled), select:not(:disabled), textarea:not(:disabled), button:not(:disabled)');
      if (target) target.focus();
    }

    function setStep(index, shouldFocus) {
      active = clamp(index);
      form.setAttribute('data-payment-wizard-active', String(active));
      steps.forEach(function (step) {
        var selected = parseStep(step.getAttribute('data-payment-wizard-step')) === active;
        step.setAttribute('aria-selected', selected ? 'true' : 'false');
        step.tabIndex = selected ? 0 : -1;
      });
      panels.forEach(function (panel, panelIndex) {
        panel.hidden = panelIndex !== active;
      });
      if (prev) prev.hidden = active === 0;
      if (next) next.hidden = active === panels.length - 1;
      if (submit) submit.hidden = active !== panels.length - 1;
      if (shouldFocus) {
        window.setTimeout(function () { focusPanel(active); }, 0);
      }
    }

    function panelFields(index) {
      var panel = panels[index];
      if (!panel) return [];
      return Array.prototype.slice.call(panel.querySelectorAll('input, select, textarea')).filter(function (field) {
        return !field.disabled;
      });
    }

    function validatePanel(index) {
      var fields = panelFields(index);
      for (var i = 0; i < fields.length; i += 1) {
        if (!fields[i].checkValidity()) {
          setStep(index, false);
          window.setTimeout(function (field) {
            field.reportValidity();
            field.focus();
          }.bind(null, fields[i]), 0);
          return false;
        }
      }
      return true;
    }

    function canMoveTo(target) {
      if (target <= active) return true;
      for (var index = active; index < target; index += 1) {
        if (!validatePanel(index)) return false;
      }
      return true;
    }

    function firstInvalidPanel() {
      for (var index = 0; index < panels.length; index += 1) {
        var fields = panelFields(index);
        for (var fieldIndex = 0; fieldIndex < fields.length; fieldIndex += 1) {
          if (!fields[fieldIndex].checkValidity()) return index;
        }
      }
      return -1;
    }

    steps.forEach(function (step) {
      step.addEventListener('click', function () {
        var target = parseStep(step.getAttribute('data-payment-wizard-step'));
        if (canMoveTo(target)) setStep(target, true);
      });
    });

    if (prev) {
      prev.addEventListener('click', function () {
        setStep(active - 1, true);
      });
    }

    if (next) {
      next.addEventListener('click', function () {
        if (validatePanel(active)) setStep(active + 1, true);
      });
    }

    if (submit) {
      submit.addEventListener('click', function (event) {
        var invalidPanel = firstInvalidPanel();
        if (invalidPanel < 0) return;
        event.preventDefault();
        setStep(invalidPanel, false);
        window.setTimeout(function () { form.reportValidity(); }, 0);
      });
    }

    form.addEventListener('invalid', function (event) {
      var panel = event.target.closest('[data-payment-wizard-panel]');
      if (!panel) return;
      var index = panels.indexOf(panel);
      if (index >= 0) setStep(index, false);
    }, true);

    form.addEventListener('submit', function (event) {
      if (form.checkValidity()) return;
      var invalidPanel = firstInvalidPanel();
      if (invalidPanel >= 0) {
        event.preventDefault();
        setStep(invalidPanel, false);
        window.setTimeout(function () { form.reportValidity(); }, 0);
      }
    });

    var modal = form.closest('[data-dashboard-modal]');
    if (modal) {
      modal.addEventListener('dashboard:modal-open', function () {
        setStep(0, false);
      });
    }
    setStep(0, false);
  });
}

function initDashboardModals() {
  if (document.documentElement.getAttribute('data-dashboard-modals-ready') === 'true') return;
  document.documentElement.setAttribute('data-dashboard-modals-ready', 'true');
  var lastOpenButton = null;

  function getModalByName(name) {
    var modals = Array.prototype.slice.call(document.querySelectorAll('[data-dashboard-modal]'));
    for (var i = 0; i < modals.length; i += 1) {
      if (modals[i].getAttribute('data-dashboard-modal') === name) {
        return modals[i];
      }
    }
    return null;
  }

  function anyOpenModal() {
    return document.querySelector('.merchant-modal[data-open="true"]');
  }

  function closeModal(modal, restoreFocus) {
    if (!modal) return;
    modal.hidden = true;
    modal.removeAttribute('data-open');
    if (!anyOpenModal()) {
      document.body.classList.remove('merchant-modal-open');
    }
    if (restoreFocus && lastOpenButton && document.body.contains(lastOpenButton)) {
      lastOpenButton.focus();
    }
  }

  function openModal(name, opener) {
    var modal = getModalByName(name);
    if (!modal) return;

    Array.prototype.slice.call(document.querySelectorAll('.merchant-modal[data-open="true"]')).forEach(function (open) {
      closeModal(open, false);
    });

    lastOpenButton = opener || null;
    modal.hidden = false;
    modal.setAttribute('data-open', 'true');
    document.body.classList.add('merchant-modal-open');
    modal.dispatchEvent(new CustomEvent('dashboard:modal-open', { bubbles: true }));

    window.setTimeout(function () {
      var target = modal.querySelector('.merchant-modal-form input:not([type="hidden"]):not(:disabled), .merchant-modal-form select:not(:disabled), .merchant-modal-form textarea:not(:disabled), .merchant-modal-form button:not(:disabled)') ||
        modal.querySelector('button:not([data-close-dashboard-modal]):not(:disabled)');
      if (target) {
        target.focus();
      }
    }, 20);
  }

  document.addEventListener('click', function (event) {
    var openButton = event.target.closest('[data-open-dashboard-modal]');
    if (openButton) {
      if (!openButton.disabled) {
        openModal(openButton.getAttribute('data-open-dashboard-modal'), openButton);
      }
      return;
    }
    var closeButton = event.target.closest('[data-close-dashboard-modal]');
    if (!closeButton) return;
    closeModal(closeButton.closest('[data-dashboard-modal]'), true);
  });

  document.addEventListener('keydown', function (event) {
    if (event.key !== 'Escape') return;
    var modal = anyOpenModal();
    if (modal) {
      closeModal(modal, true);
    }
  });
}

// Each network and asset row scrolls independently. Arrow keys move focus,
// Enter or Space commits the choice without changing a draft while browsing.
function initTransferPicker(group) {
  const rail = group.querySelector('.withdraw-rail');
  const arrows = group.querySelectorAll('[data-scroll]');
  function update() {
    const end = rail.scrollWidth - rail.clientWidth;
    arrows.forEach(button => {
      button.hidden = end <= 1;
      button.disabled = button.dataset.scroll === '-1' ? rail.scrollLeft < 1 : rail.scrollLeft >= end - 1;
    });
  }
  function reveal(button) {
    const offset = button.getBoundingClientRect().left - rail.getBoundingClientRect().left;
    if (offset < 0) rail.scrollLeft += offset - 4;
    else if (offset + button.offsetWidth > rail.clientWidth) rail.scrollLeft += offset + button.offsetWidth - rail.clientWidth + 4;
  }
  let pageWidth = 0;
  arrows.forEach(button => button.addEventListener('click', () => {
    rail.scrollBy({left: Number(button.dataset.scroll) * pageWidth});
  }));
  rail.addEventListener('scroll', update, {passive: true});
  rail.addEventListener('keydown', event => {
    if (!['ArrowRight', 'ArrowLeft', 'Home', 'End'].includes(event.key)) return;
    const items = Array.from(rail.children).filter(item => !item.hidden);
    const pos = items.indexOf(event.target);
    if (pos < 0) return;
    event.preventDefault();
    const index = event.key === 'Home' ? 0 : event.key === 'End' ? items.length - 1 :
      (pos + (event.key === 'ArrowRight' ? 1 : -1) + items.length) % items.length;
    items[index].focus({preventScroll:true});
    reveal(items[index]);
  });
  const observer = new ResizeObserver(() => {
    if (!rail.isConnected) return observer.disconnect();
    if (!rail.clientWidth) return;
    const style = getComputedStyle(rail);
    const gap = parseFloat(style.columnGap);
    pageWidth = rail.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) + gap;
    const columns = Math.max(1, Math.floor(pageWidth / 68));
    rail.style.setProperty('--item-width', (pageWidth / columns - gap) + 'px');
    const active = rail.querySelector('[aria-pressed=true]');
    if (active) reveal(active);
    update();
  });
  observer.observe(rail);
  return selected => {
    for (const button of rail.children) button.setAttribute('aria-pressed', String(button === selected));
    if (selected) reveal(selected);
    update();
  };
}

function initMerchantRescanFeedback() {
  const form = document.querySelector('[data-rescan-form]');
  if (!form || form.dataset.rescanReady) return;
  form.dataset.rescanReady = 'true';
  const select = initTransferPicker(form.querySelector('[data-network-picker]'));
  const chain = form.elements.chain, hash = form.elements.tx_hash;
  const submit = form.querySelector('[data-rescan-submit]');
  const badge = form.querySelector('[data-address-chain]');
  const feedback = form.querySelector('[data-rescan-feedback]');
  const elapsed = form.querySelector('[data-rescan-elapsed]');
  const feedbackText = form.querySelector('[data-rescan-feedback-text]');
  function update() {
    submit.disabled = !chain.value || !hash.value.trim() || !feedback.hidden;
  }
  form.querySelectorAll('[data-network]').forEach(button => button.addEventListener('click', () => {
    select(button);
    chain.value = button.dataset.network;
    badge.textContent = button.dataset.label;
    badge.classList.toggle('is-testnet', !!button.dataset.testnet);
    hash.placeholder = chain.value === 'solana' ? 'İşlem imzasını yapıştırın' : 'İşlem kimliğini (TxID) yapıştırın';
    update();
  }));
  hash.addEventListener('input', update);
  form.addEventListener('submit', event => {
    if (submit.disabled || !chain.value || !hash.value.trim()) return event.preventDefault();
    hash.value = hash.value.trim();
    const startedAt = Date.now();
    form.setAttribute('aria-busy', 'true');
    form.querySelector('[data-network-picker]').inert = true;
    hash.readOnly = true;
    submit.disabled = true;
    submit.textContent = 'İşleniyor…';
    feedback.hidden = false;
    const timer = setInterval(() => {
      if (!form.isConnected) return clearInterval(timer);
      const seconds = Math.floor((Date.now() - startedAt) / 1000);
      elapsed.textContent = seconds + ' sn';
      if (seconds === 20) feedbackText.textContent = 'Ağ yanıtı gecikti. Kontrol sürüyor…';
    }, 1000);
  });
}

function initMerchantProductsTabs() {
  document.querySelectorAll('[data-products-workspace]').forEach(function (workspace, workspaceIndex) {
    var tabs = Array.prototype.slice.call(workspace.querySelectorAll('[data-products-tab]'));
    var panels = Array.prototype.slice.call(workspace.querySelectorAll('[data-products-panel]'));
    if (!tabs.length || !panels.length) return;

    function navigates(tab) {
      var href = tab.getAttribute('href') || '';
      return href && href !== '#';
    }

    tabs.forEach(function (tab, index) {
      var name = tab.getAttribute('data-products-tab');
      var panel = null;
      for (var i = 0; i < panels.length; i += 1) {
        if (panels[i].getAttribute('data-products-panel') === name) {
          panel = panels[i];
          break;
        }
      }
      if (!panel) return;

      var tabID = tab.id || 'merchant-products-tab-' + workspaceIndex + '-' + index;
      var panelID = panel.id || 'merchant-products-panel-' + workspaceIndex + '-' + index;
      tab.id = tabID;
      panel.id = panelID;
      tab.setAttribute('aria-controls', panelID);
      panel.setAttribute('role', 'tabpanel');
      panel.setAttribute('aria-labelledby', tabID);
      tab.setAttribute('tabindex', tab.getAttribute('aria-selected') === 'true' ? '0' : '-1');
    });

    function activate(name, focusTab) {
      tabs.forEach(function (tab) {
        var selected = tab.getAttribute('data-products-tab') === name;
        tab.setAttribute('aria-selected', selected ? 'true' : 'false');
        tab.setAttribute('tabindex', selected ? '0' : '-1');
        if (selected && focusTab) {
          tab.focus();
        }
      });
      panels.forEach(function (panel) {
        panel.hidden = panel.getAttribute('data-products-panel') !== name;
      });
    }

    tabs.forEach(function (tab, index) {
      tab.addEventListener('click', function () {
        if (navigates(tab)) return;
        activate(tab.getAttribute('data-products-tab'), false);
      });
      tab.addEventListener('keydown', function (event) {
        var nextIndex = index;
        if (event.key === 'ArrowRight') nextIndex = (index + 1) % tabs.length;
        if (event.key === 'ArrowLeft') nextIndex = (index - 1 + tabs.length) % tabs.length;
        if (event.key === 'Home') nextIndex = 0;
        if (event.key === 'End') nextIndex = tabs.length - 1;
        if (nextIndex === index) return;
        event.preventDefault();
        var nextTab = tabs[nextIndex];
        if (navigates(nextTab)) {
          nextTab.focus();
          return;
        }
        activate(nextTab.getAttribute('data-products-tab'), true);
      });
    });

    var selectedTab = workspace.querySelector('[data-products-tab][aria-selected="true"]') || tabs[0];
    activate(selectedTab.getAttribute('data-products-tab'), false);
  });
}

function initPanelTree() {
  const root = document.querySelector('.panel-tree');
  if (!root || root.dataset.ready) return;
  root.dataset.ready = 'true';
  const toggle = root.querySelector('.tree-toggle');
  const body = root.querySelector('.tree-body');
  const search = root.querySelector('.tree-search');
  const input = search.querySelector('input');
  const empty = body.querySelector('.tree-empty');
  const branches = Array.from(body.querySelectorAll('details'));
  const links = Array.from(body.querySelectorAll('a'));
  let current = body.querySelector('[aria-current="page"]');
  const mobile = matchMedia(root.classList.contains('admin-tree') ? '(max-width:1023px)' : '(max-width:1100px)');
  const normalize = text => text.toLocaleLowerCase('tr').normalize('NFD')
    .replace(/ı/g, 'i').replace(/[\u0300-\u036f\s]/g, '');
  const labels = links.map(link => {
    const title = link.closest('details')?.querySelector('summary').textContent || '';
    const name = link.querySelector('span:not(.merchant-nav-badge)').textContent;
    return { link, text: normalize(title + name), home: link.hasAttribute('data-tree-home') };
  });

  function revealCurrent() {
    if (!current || !current.getClientRects().length) return;
    const box = body.getBoundingClientRect();
    const active = current.getBoundingClientRect();
    if (active.top < box.top || active.bottom > box.bottom) {
      body.scrollTop += active.top - box.top - (box.height - active.height) / 2;
    }
  }

  function filter() {
    const query = normalize(input.value);
    let found = false;
    for (const { link, text, home } of labels) {
      const match = text.includes(query);
      link.hidden = !home && !match;
      if (match) found = true;
    }
    for (const item of branches) {
      item.hidden = !item.querySelector('a:not([hidden])');
      item.open = query ? !item.hidden : item.contains(current);
    }
    empty.hidden = found;
    body.scrollTop = 0;
    if (!query) revealCurrent();
  }

  function display(open) {
    toggle.hidden = !mobile.matches;
    toggle.setAttribute('aria-expanded', String(open));
    body.hidden = search.hidden = !open;
    if (open && mobile.matches) root.scrollIntoView({ block: 'nearest' });
    if (open && !input.value) revealCurrent();
  }

  function labelToggle() {
    if (current) toggle.querySelector('span').textContent = current.querySelector('span:not(.merchant-nav-badge)').textContent;
  }

  // Take the active link, badges and open branch from a freshly loaded page.
  // Returns false when the menus differ and the caller has to replace this one.
  root.syncTree = incoming => {
    const next = Array.from(incoming.querySelectorAll('.tree-body a'));
    if (next.length !== links.length || next.some((link, i) => link.getAttribute('href') !== links[i].getAttribute('href'))) return false;
    current = null;
    links.forEach((link, i) => {
      if (next[i].getAttribute('aria-current') === 'page') {
        link.setAttribute('aria-current', 'page');
        current = link;
      } else {
        link.removeAttribute('aria-current');
      }
      link.querySelector('.merchant-nav-badge')?.remove();
      const badge = next[i].querySelector('.merchant-nav-badge');
      if (badge) link.append(badge);
    });
    input.value = '';
    filter();
    labelToggle();
    display(!mobile.matches);
    return true;
  };

  labelToggle();
  input.addEventListener('input', filter);
  toggle.addEventListener('click', () => display(body.hidden));
  root.addEventListener('keydown', event => {
    if (event.key !== 'Escape') return;
    if (input.value) {
      event.preventDefault();
      input.value = '';
      filter();
      input.focus();
    } else if (mobile.matches) {
      display(false);
      toggle.focus();
    }
  });
  const resizeTree = () => display(!mobile.matches);
  mobile.addEventListener('change', resizeTree);
  root.disposeTree = () => mobile.removeEventListener('change', resizeTree);
  resizeTree();
}

// All monetary arithmetic stays in the asset's smallest unit.
function withdrawalUnits(value, decimals) {
  if (!/^\d*\.?\d*$/.test(value) || !/\d/.test(value)) return null;
  const [whole, fraction = ''] = value.split('.');
  if (fraction.length > decimals) return null;
  return BigInt(whole + fraction.padEnd(decimals, '0'));
}

function withdrawalDisplay(raw, decimals) {
  const digits = raw.toString().padStart(decimals + 1, '0');
  if (!decimals) return digits;
  const fraction = digits.slice(-decimals).replace(/0+$/, '');
  return digits.slice(0, -decimals) + (fraction ? '.' + fraction : '');
}

function initMerchantWithdrawalBalance(draft) {
  const form = document.querySelector('[data-withdrawal-form]');
  if (!form || form._withdrawalReady) return;
  form._withdrawalReady = true;
  const get = selector => form.querySelector(selector);
  const field = name => form.elements.namedItem(name);
  const wallet = field('wallet_id'), asset = field('asset'), amount = field('amount');
  const address = field('to_address'), note = field('note');
  const edit = get('[data-withdraw-edit]'), review = get('[data-withdraw-review]');
  const inspect = get('[data-inspect]'), confirm = get('[data-confirm]');
  const percent = get('[data-percent]'), slider = get('[data-slider]');
  const warning = get('[data-withdraw-error]'), status = get('#withdraw-address-status');
  const amountStatus = get('#withdraw-amount-status');
  const networks = Array.from(form.querySelectorAll('[data-network]'));
  const options = Array.from(form.querySelectorAll('[data-withdraw-asset]'));
  const markNetwork = initTransferPicker(get('[data-network-picker]'));
  const markAsset = initTransferPicker(get('[data-asset-picker]'));
  const balances = Array.from(get('[data-withdrawal-balances]').children, el => el.dataset);
  const bps = BigInt(get('[data-withdrawal-balances]').dataset.bps);
  let choice, decimals, available, maximum, allocation = 0;
  let addressTimer, check, verified = '', reviewed = '', sent = false;

  function balance(option) {
    return balances.find(row => row.walletId === wallet.value && row.assetKey === option.dataset.balanceKey);
  }
  function funded(option) {
    return isPositiveIntegerString(balance(option)?.availableRaw);
  }
  function fill(selector, text) {
    form.querySelectorAll(selector).forEach(el => { el.textContent = text; });
  }
  function showWarning(text) {
    warning.textContent = text;
    warning.hidden = !text;
  }
  function showPercent(value) {
    allocation = value;
    const label = withdrawalDisplay(BigInt(value), 2);
    percent.value = label;
    percent.style.width = (label.length + 0.1) + 'ch';
    slider.value = label;
    slider.setAttribute('aria-valuetext', label + '%');
    slider.style.setProperty('--progress', label + '%');
    get('[data-step="-1"]').disabled = !maximum || !value;
    get('[data-step="1"]').disabled = !maximum || value === 10000;
  }
  function updateAmount(part) {
    const units = withdrawalUnits(amount.value, decimals);
    const fee = units === null ? 0n : units * bps / 10000n;
    const total = (units || 0n) + fee;
    const money = value => withdrawalDisplay(value, decimals) + ' ' + choice.symbol;
    fill('[data-fee]', money(fee));
    fill('[data-total]', money(total));
    fill('[data-send]', money(units || 0n));
    const share = maximum && units ? Number((units * 10000n) / maximum) : 0;
    showPercent(part ?? Math.min(10000, share));
    let error = '';
    if (!maximum) error = 'Bu kaynakta seçilen varlık için çekilebilir bakiye yok.';
    else if (amount.value && units === null) {
      error = /^\d*\.\d+$/.test(amount.value)
        ? choice.symbol + ' için en fazla ' + decimals + ' ondalık basamak kullanabilirsiniz.'
        : 'Tutarı rakamlarla girin. Ondalık ayırıcı olarak virgül veya nokta kullanabilirsiniz.';
    }
    else if (amount.value && !units) error = 'Sıfırdan büyük bir tutar girin.';
    else if (total > available) error = 'Tutar ve komisyon kullanılabilir bakiyeyi aşıyor.';
    else if (!units && part > 0) error = 'Bu yüzde en küçük ' + choice.symbol + ' biriminin altında kalıyor. Daha yüksek bir yüzde seçin.';
    amountStatus.hidden = !error;
    amountStatus.textContent = error;
    amount.setAttribute('aria-invalid', String(!!error));
    inspect.disabled = !!error || !units || !verified || verified !== address.value.trim();
  }
  function allocate(value) {
    if (!maximum) return;
    const part = Math.min(10000, Math.max(0, value));
    const units = maximum * BigInt(part) / 10000n;
    amount.value = units ? withdrawalDisplay(units, decimals) : '';
    updateAmount(part);
  }
  function validateAddress() {
    clearTimeout(addressTimer);
    check?.abort();
    verified = '';
    inspect.disabled = true;
    const recipient = address.value.trim();
    status.hidden = !recipient;
    status.textContent = recipient ? 'Adres doğrulanıyor…' : '';
    address.removeAttribute('aria-invalid');
    if (!recipient) return;
    const controller = new AbortController();
    check = controller;
    addressTimer = setTimeout(async () => {
      if (!form.isConnected) return;
      try {
        const response = await fetch('/merchant/withdrawals/validate-address', {
          method: 'POST', signal: controller.signal,
          body: new URLSearchParams({asset: asset.value, to_address: recipient})
        });
        if (!response.ok) throw new Error();
        const result = await response.json();
        if (controller.signal.aborted) return;
        if (result.valid === true) verified = recipient;
        status.textContent = verified ? 'Adres biçimi geçerli' : 'Adres seçilen ağ için geçersiz.';
      } catch {
        if (controller.signal.aborted) return;
        status.textContent = 'Adres doğrulanamadı. Yeniden denemek için adresi düzenleyin.';
      }
      address.setAttribute('aria-invalid', String(!verified));
      updateAmount(allocation);
    }, 250);
  }
  function selectAsset(option) {
    choice = option.dataset;
    asset.value = choice.value;
    markAsset(option);
    fill('[data-address-chain]', choice.chainLabel);
    fill('[data-selected-token]', choice.shortToken);
    get('[data-selected-token]').title = choice.token;
    decimals = Number(choice.decimals);
    const row = balance(option);
    available = funded(option) ? BigInt(row.availableRaw) : 0n;
    maximum = withdrawalUnits(row?.max || '0', decimals) || 0n;
    fill('[data-available]', withdrawalDisplay(available, decimals) + ' ' + choice.symbol);
    fill('[data-locked]', (row?.locked || '0') + ' ' + choice.symbol);
    fill('[data-withdraw-symbol]', choice.symbol);
    form.querySelectorAll('[data-withdraw-logo]').forEach(img => {
      img.hidden = !choice.logo;
      if (choice.logo) img.src = choice.logo;
    });
    form.querySelectorAll('[data-part], [data-percent], [data-slider]').forEach(el => { el.disabled = !maximum; });
    amount.value = '';
    showWarning('');
    updateAmount();
    validateAddress();
  }
  function selectNetwork(chain, preferred) {
    const items = options.filter(option => option.dataset.chain === chain);
    const selected = items.find(item => item.dataset.value === preferred) || items.find(funded) ||
      items.find(item => !item.dataset.token) || items[0];
    if (!selected) return;
    if (choice && choice.chain !== chain) address.value = '';
    options.forEach(item => { item.hidden = item.dataset.chain !== chain; });
    markNetwork(networks.find(button => button.dataset.network === chain));
    selectAsset(selected);
  }
  options.forEach(option => option.addEventListener('click', () => {
    if (!option.hidden && option.dataset.value !== asset.value) selectAsset(option);
  }));
  networks.forEach(button => {
    button.hidden = !options.some(option => option.dataset.chain === button.dataset.network);
    button.addEventListener('click', () => {
      if (choice.chain !== button.dataset.network) selectNetwork(button.dataset.network);
    });
  });
  wallet.addEventListener('change', () => selectNetwork(choice.chain, asset.value));
  address.addEventListener('input', validateAddress);
  form.cancelAddressCheck = () => {
    clearTimeout(addressTimer);
    check?.abort();
  };
  amount.addEventListener('input', () => {
    const value = amount.value;
    const normalized = value.trim().replace(',', '.');
    if (normalized !== value) {
      // Replacing the value moves the caret to the end, even for a single comma.
      const offset = value.length - value.trimStart().length;
      const start = Math.max(0, amount.selectionStart - offset);
      const end = Math.max(0, amount.selectionEnd - offset);
      amount.value = normalized;
      amount.setSelectionRange(start, end);
    }
    updateAmount();
  });
  slider.addEventListener('input', () => allocate(Math.round(slider.valueAsNumber * 100)));
  form.querySelectorAll('[data-part],[data-step]').forEach(button => {
    button.addEventListener('click', () => allocate(button.dataset.part !== undefined ?
      Number(button.dataset.part) * 100 : allocation + Number(button.dataset.step) * 100));
  });
  percent.addEventListener('focus', () => percent.select());
  percent.addEventListener('input', () => { percent.style.width = (percent.value.length + 1) + 'ch'; });
  percent.addEventListener('change', () => {
    const units = withdrawalUnits(percent.value.replace(',', '.'), 2);
    if (units === null) showPercent(allocation);
    else allocate(Number(units));
  });
  percent.addEventListener('keydown', event => {
    if (event.key === 'Enter' || event.key === 'Escape') {
      event.preventDefault();
      if (event.key === 'Escape') showPercent(allocation);
      percent.blur();
    }
  });
  function fingerprint() {
    return JSON.stringify([wallet.value, asset.value, address.value, amount.value, note.value]);
  }
  function back() {
    reviewed = '';
    edit.hidden = false;
    review.hidden = confirm.disabled = true;
    updateAmount(allocation);
    inspect.focus();
  }
  get('[data-back]').addEventListener('click', back);
  form.addEventListener('submit', event => {
    if (sent) return event.preventDefault();
    if (!review.hidden && event.submitter === confirm && reviewed === fingerprint()) {
      sent = true;
      confirm.disabled = true;
      confirm.textContent = 'Talep gönderiliyor…';
      return;
    }
    event.preventDefault();
    if (!review.hidden) return back();
    updateAmount(allocation);
    if (inspect.disabled) return;
    address.value = verified;
    amount.value = withdrawalDisplay(withdrawalUnits(amount.value, decimals), decimals);
    get('.withdraw-summary').style.setProperty('--review-width', Math.max(1, get('[data-send]').textContent.length * 0.59));
    fill('[data-review-chain]', choice.chainLabel);
    fill('[data-review-wallet]', wallet.selectedOptions[0].textContent);
    fill('[data-review-address]', verified);
    fill('[data-review-token]', choice.token);
    get('[data-review-token]').closest('div').hidden = !choice.token;
    fill('[data-review-note]', note.value);
    get('[data-review-note]').parentElement.hidden = !note.value.trim();
    reviewed = fingerprint();
    edit.hidden = true;
    review.hidden = confirm.disabled = false;
    review.querySelector('h3').focus();
  });

  const initial = balances.find(row => isPositiveIntegerString(row.availableRaw) &&
    options.some(option => option.dataset.balanceKey === row.assetKey));
  if (initial) wallet.value = initial.walletId;
  const restore = draft && Array.from(wallet.options).some(item => item.value === draft.wallet) &&
    options.find(option => option.dataset.value === draft.asset);
  if (restore) wallet.value = draft.wallet;
  const firstFunded = networks.map(button => options.find(item => item.dataset.chain === button.dataset.network && funded(item))).find(Boolean);
  const first = restore || firstFunded || options.find(item => !item.dataset.token && item.dataset.chain === networks[0]?.dataset.network) || options[0];
  selectNetwork(first.dataset.chain, first.dataset.value);
  if (restore) {
    amount.value = draft.amount;
    note.value = draft.note;
    get('.withdraw-note').open = draft.noteOpen;
    address.value = draft.address;
    updateAmount();
    validateAddress();
    if (draft.focus) {
      const input = field(draft.focus);
      input?.focus({preventScroll: true});
      if (draft.selection) input?.setSelectionRange(...draft.selection);
    }
    if (draft.review) showWarning('Bakiye veya komisyon değişti. Talebi tekrar inceleyin.');
  } else if (draft) {
    showWarning('Seçtiğiniz kaynak veya varlık artık kullanılamıyor. Yeniden seçim yapın.');
  }
}

// Replace changed server data without transferring a draft to another asset or account.
function refreshWithdrawal(region, next) {
  const form = region.querySelector('form');
  const active = form?.contains(document.activeElement) ? document.activeElement : null;
  const draft = form && {
    wallet: form.elements.wallet_id.value, asset: form.elements.asset.value,
    amount: form.elements.amount.value, address: form.elements.to_address.value,
    note: form.elements.note.value, noteOpen: form.querySelector('.withdraw-note').open,
    focus: active?.name,
    selection: active?.selectionStart != null ? [active.selectionStart, active.selectionEnd] : null,
    review: !form.querySelector('[data-withdraw-review]').hidden
  };
  form?.cancelAddressCheck?.();
  region.replaceChildren(...next.childNodes);
  initMerchantWithdrawalBalance(draft);
}

function initPortalJWTProtection() {
  attachPortalJWTInputs();
  patchPortalJWTFetch();
}

function portalJWTCookie(name) {
  var prefix = name + '=';
  var cookies = document.cookie ? document.cookie.split(';') : [];
  for (var i = 0; i < cookies.length; i += 1) {
    var cookie = cookies[i].trim();
    if (cookie.indexOf(prefix) === 0) {
      return decodeURIComponent(cookie.slice(prefix.length));
    }
  }
  return '';
}

function portalJWTToken() {
  return portalJWTCookie('gateway_portal_jwt');
}

function attachPortalJWTInputs(root) {
  var token = portalJWTToken();
  if (!token) return;
  (root || document).querySelectorAll('form').forEach(function (form) {
    var method = (form.getAttribute('method') || 'get').toLowerCase();
    if (method !== 'post') return;
    var input = form.querySelector('input[name="_portal_jwt"]');
    if (!input) {
      input = document.createElement('input');
      input.type = 'hidden';
      input.name = '_portal_jwt';
      form.appendChild(input);
    }
    input.value = token;
  });
}

function patchPortalJWTFetch() {
  if (!window.fetch || window.fetch.__portalJWTPatched) return;
  var originalFetch = window.fetch;
  window.fetch = function (input, init) {
    init = init || {};
    var method = (init.method || (input && input.method) || 'GET').toUpperCase();
    if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS') {
      var url = typeof input === 'string' ? input : (input && input.url) || '';
      var sameOrigin = !url || url.indexOf('/') === 0 || url.indexOf(window.location.origin) === 0;
      var token = portalJWTToken();
      if (sameOrigin && token) {
        var headers = new Headers(init.headers || (input && input.headers) || {});
        if (!headers.has('X-Portal-JWT')) {
          headers.set('X-Portal-JWT', token);
        }
        init.headers = headers;
        if (!init.credentials) {
          init.credentials = 'same-origin';
        }
      }
    }
    return originalFetch(input, init);
  };
  window.fetch.__portalJWTPatched = true;
}

function initAdminRichSelects() {
  var controls = [];

  document.querySelectorAll('select[data-rich-select], .admin-vscode-body select, .merchant-workbench select, .merchant-modal-form select').forEach(function (select) {
    if (!shouldEnhanceSelect(select)) return;
    if (select.getAttribute('data-rich-select-ready') === 'true') return;
    select.setAttribute('data-rich-select-ready', 'true');

    var kind = select.getAttribute('data-rich-select') || inferRichSelectKind(select);
    var placeholder = select.getAttribute('data-placeholder') || selectPlaceholder(select);
    var root = document.createElement('div');
    var trigger = document.createElement('button');
    var avatar = document.createElement('span');
    var copy = document.createElement('span');
    var primary = document.createElement('span');
    var meta = document.createElement('span');
    var chip = document.createElement('span');
    var caret = document.createElement('span');
    var menu = document.createElement('div');
    var searchWrap = document.createElement('div');
    var search = document.createElement('input');
    var optionsEl = document.createElement('div');
    var preview = null;
    var menuPlacementActive = false;

    root.className = 'admin-rich-select';
    root.setAttribute('data-kind', kind);
    root.setAttribute('data-open', 'false');
    root.setAttribute('data-empty', 'true');
    if (isCompactSelect(select)) {
      root.setAttribute('data-size', 'compact');
    }

    trigger.type = 'button';
    trigger.className = 'admin-rich-trigger';
    trigger.setAttribute('aria-haspopup', 'listbox');
    trigger.setAttribute('aria-expanded', 'false');

    avatar.className = 'admin-rich-avatar';
    copy.className = 'admin-rich-copy';
    primary.className = 'admin-rich-primary';
    meta.className = 'admin-rich-meta';
    chip.className = 'admin-rich-chip';
    caret.className = 'admin-rich-caret';
    caret.setAttribute('aria-hidden', 'true');

    menu.className = 'admin-rich-menu';
    menu.hidden = true;

    searchWrap.className = 'admin-rich-search-wrap';
    search.className = 'admin-rich-search';
    search.type = 'search';
    search.autocomplete = 'off';
    search.spellcheck = false;
    search.placeholder = 'Ara';

    optionsEl.className = 'admin-rich-options';
    optionsEl.setAttribute('role', 'listbox');

    copy.appendChild(primary);
    copy.appendChild(meta);
    trigger.appendChild(avatar);
    trigger.appendChild(copy);
    trigger.appendChild(chip);
    trigger.appendChild(caret);
    searchWrap.appendChild(search);
    menu.appendChild(searchWrap);
    menu.appendChild(optionsEl);
    root.appendChild(trigger);
    root.appendChild(menu);
    if (kind === 'wallet') {
      preview = document.createElement('div');
      preview.className = 'admin-rich-preview';
      preview.setAttribute('data-visible', 'false');
      root.appendChild(preview);
    }

    select.classList.add('admin-native-select-hidden');
    select.setAttribute('tabindex', '-1');
    select.parentNode.insertBefore(root, select.nextSibling);

    function optionRecords() {
      return Array.prototype.slice.call(select.options).filter(function (option) {
        if (option.disabled || option.hidden) return false;
        return option.value !== '' || !select.required;
      }).map(function (option) {
        return readOption(option);
      });
    }

    function selectedRecord() {
      var option = select.options[select.selectedIndex];
      if (!option || !option.value) return null;
      return readOption(option);
    }

    function currentPlaceholder() {
      return select.getAttribute('data-placeholder') || placeholder;
    }

    function updateTrigger() {
      var record = selectedRecord();
      var empty = !record;
      var placeholderText = currentPlaceholder();
      trigger.disabled = select.disabled;
      root.setAttribute('data-disabled', select.disabled ? 'true' : 'false');
      root.setAttribute('data-empty', empty ? 'true' : 'false');
      renderRichAvatar(avatar, empty ? { avatar: initials(placeholderText) } : record);
      primary.textContent = empty ? placeholderText : record.primary;
      meta.textContent = empty ? '' : record.meta;
      meta.hidden = empty || !record.meta;
      chip.textContent = empty ? '' : record.chip;
      chip.hidden = empty || !record.chip;
    }

    function renderOptions(query) {
      var normalizedQuery = normalize(query);
      var records = optionRecords().filter(function (record) {
        return !normalizedQuery || record.search.indexOf(normalizedQuery) !== -1;
      });
      optionsEl.textContent = '';

      if (records.length === 0) {
        var empty = document.createElement('div');
        empty.className = 'admin-rich-empty';
        empty.textContent = 'Sonuç yok';
        optionsEl.appendChild(empty);
        return;
      }

      var lastGroup = null;
      records.forEach(function (record) {
        if (record.group && record.group !== lastGroup) {
          lastGroup = record.group;
          var group = document.createElement('div');
          group.className = 'admin-rich-group';
          group.textContent = record.group;
          optionsEl.appendChild(group);
        }
        var optionButton = document.createElement('button');
        optionButton.type = 'button';
        optionButton.className = 'admin-rich-option';
        optionButton.setAttribute('role', 'option');
        optionButton.setAttribute('aria-selected', record.value === select.value ? 'true' : 'false');
        optionButton.setAttribute('data-value', record.value);

        var optionAvatar = document.createElement('span');
        var optionCopy = document.createElement('span');
        var optionPrimary = document.createElement('span');
        var optionMeta = document.createElement('span');
        var optionChip = document.createElement('span');
        var optionCheck = document.createElement('span');

        optionAvatar.className = 'admin-rich-avatar';
        renderRichAvatar(optionAvatar, record);
        optionCopy.className = 'admin-rich-copy';
        optionPrimary.className = 'admin-rich-primary';
        optionPrimary.textContent = record.primary;
        optionMeta.className = 'admin-rich-meta';
        optionMeta.textContent = record.meta;
        optionMeta.hidden = !record.meta;
        optionChip.className = 'admin-rich-chip';
        optionChip.textContent = record.chip;
        optionChip.hidden = !record.chip;
        optionCheck.className = 'admin-rich-check';
        optionCheck.setAttribute('aria-hidden', 'true');

        optionCopy.appendChild(optionPrimary);
        optionCopy.appendChild(optionMeta);
        optionButton.appendChild(optionAvatar);
        optionButton.appendChild(optionCopy);
        optionButton.appendChild(optionChip);
        optionButton.appendChild(optionCheck);

        optionButton.addEventListener('click', function () {
          choose(record.value);
        });
        optionButton.addEventListener('keydown', function (event) {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            choose(record.value);
            return;
          }
          if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
            event.preventDefault();
            focusSiblingOption(optionButton, event.key === 'ArrowDown' ? 1 : -1);
            return;
          }
          if (event.key === 'Escape') {
            event.preventDefault();
            closeMenu();
            trigger.focus();
          }
        });

        optionsEl.appendChild(optionButton);
      });
    }

    function choose(value) {
      select.value = value;
      root.setAttribute('data-invalid', 'false');
      select.dispatchEvent(new Event('change', { bubbles: true }));
      updateTrigger();
      renderOptions(search.value);
      closeMenu();
      trigger.focus();
    }

    function openMenu() {
      controls.forEach(function (control) {
        if (control.root !== root) control.close();
      });
      var searchable = kind === 'wallet' || kind === 'asset' || optionRecords().length > 7;
      root.setAttribute('data-open', 'true');
      trigger.setAttribute('aria-expanded', 'true');
      portalMenu();
      menu.hidden = false;
      search.value = '';
      searchWrap.hidden = !searchable;
      renderOptions('');
      positionMenu();
      enableMenuPlacement();
      window.setTimeout(function () {
        positionMenu();
        var selected = optionsEl.querySelector('[aria-selected="true"]');
        if (selected) selected.scrollIntoView({ block: 'nearest' });
        if (searchable) {
          search.focus();
          return;
        }
        if (selected) {
          selected.focus();
          return;
        }
        focusFirstOption();
      }, 0);
    }

    function closeMenu() {
      root.setAttribute('data-open', 'false');
      trigger.setAttribute('aria-expanded', 'false');
      menu.hidden = true;
      disableMenuPlacement();
      resetMenuPlacement();
      restoreMenu();
    }

    function toggleMenu() {
      if (menu.hidden) openMenu();
      else closeMenu();
    }

    trigger.addEventListener('click', function (event) {
      event.preventDefault();
      toggleMenu();
    });

    trigger.addEventListener('keydown', function (event) {
      if (event.key === 'Enter' || event.key === ' ' || event.key === 'ArrowDown') {
        event.preventDefault();
        openMenu();
      }
    });

    search.addEventListener('input', function () {
      renderOptions(search.value);
    });

    search.addEventListener('keydown', function (event) {
      if (event.key === 'ArrowDown') {
        event.preventDefault();
        focusFirstOption();
        return;
      }
      if (event.key === 'Escape') {
        event.preventDefault();
        closeMenu();
        trigger.focus();
      }
    });

    select.addEventListener('change', function () {
      root.setAttribute('data-invalid', 'false');
      updateTrigger();
      updatePreview();
      renderOptions(search.value);
    });

    select.addEventListener('invalid', function (event) {
      event.preventDefault();
      root.setAttribute('data-invalid', 'true');
      openMenu();
      trigger.focus();
    });

    controls.push({ root: root, menu: menu, close: closeMenu });
    updateTrigger();
    updatePreview();

    function enableMenuPlacement() {
      if (menuPlacementActive) return;
      menuPlacementActive = true;
      window.addEventListener('resize', positionMenu);
      window.addEventListener('scroll', positionMenu, true);
    }

    function disableMenuPlacement() {
      if (!menuPlacementActive) return;
      menuPlacementActive = false;
      window.removeEventListener('resize', positionMenu);
      window.removeEventListener('scroll', positionMenu, true);
    }

    function resetMenuPlacement() {
      menu.removeAttribute('data-floating');
      [
        'position',
        'zIndex',
        'left',
        'right',
        'top',
        'bottom',
        'width',
        'maxHeight',
      ].forEach(function (name) {
        menu.style[name] = '';
      });
      optionsEl.style.maxHeight = '';
    }

    function portalMenu() {
      if (menu.parentNode !== document.body) {
        document.body.appendChild(menu);
      }
    }

    function restoreMenu() {
      if (menu.parentNode !== root) {
        root.appendChild(menu);
      }
    }

    function positionMenu() {
      if (menu.hidden) return;

      var viewportWidth = document.documentElement.clientWidth || window.innerWidth || 0;
      var viewportHeight = window.innerHeight || document.documentElement.clientHeight || 0;
      if (!viewportWidth || !viewportHeight) return;

      var padding = 12;
      var gap = 8;
      var rect = trigger.getBoundingClientRect();
      var availableWidth = Math.max(0, viewportWidth - (padding * 2));
      var width = Math.min(Math.max(rect.width, 260), availableWidth);
      var left = Math.min(Math.max(rect.left, padding), viewportWidth - width - padding);
      if (left < padding) left = padding;

      var spaceBelow = viewportHeight - rect.bottom - padding;
      var spaceAbove = rect.top - padding;
      var openAbove = spaceBelow < 220 && spaceAbove > spaceBelow;
      var availableHeight = Math.max(160, (openAbove ? spaceAbove : spaceBelow) - gap);

      menu.setAttribute('data-floating', 'true');
      menu.style.position = 'fixed';
      menu.style.zIndex = '240';
      menu.style.left = left + 'px';
      menu.style.right = 'auto';
      menu.style.bottom = 'auto';
      menu.style.width = width + 'px';
      menu.style.maxHeight = Math.min(360, availableHeight) + 'px';

      var searchHeight = searchWrap.hidden ? 0 : searchWrap.getBoundingClientRect().height;
      optionsEl.style.maxHeight = Math.max(96, Math.min(300, availableHeight - searchHeight - 8)) + 'px';

      var menuHeight = menu.getBoundingClientRect().height;
      var top = openAbove ? rect.top - gap - menuHeight : rect.bottom + gap;
      top = Math.min(Math.max(top, padding), viewportHeight - menuHeight - padding);
      menu.style.top = top + 'px';
    }

    function updatePreview() {
      if (!preview) return;
      var record = selectedRecord();
      if (!record) {
        preview.textContent = '';
        preview.setAttribute('data-visible', 'false');
        return;
      }
      preview.textContent = '';
      preview.setAttribute('data-visible', 'true');

      var head = document.createElement('div');
      var copy = document.createElement('div');
      var title = document.createElement('p');
      var subtitle = document.createElement('p');
      var badge = document.createElement('span');
      var grid = document.createElement('div');

      head.className = 'admin-rich-preview-head';
      title.className = 'admin-rich-preview-title';
      subtitle.className = 'admin-rich-preview-subtitle';
      badge.className = 'admin-rich-preview-badge';
      grid.className = 'admin-rich-preview-grid';

      title.textContent = record.details.merchant || record.primary;
      subtitle.textContent = record.details.domain || record.meta;
      badge.textContent = record.details.kind || record.chip;

      copy.appendChild(title);
      copy.appendChild(subtitle);
      head.appendChild(copy);
      if (badge.textContent) head.appendChild(badge);
      preview.appendChild(head);

      [
        ['Domain ID', record.details.domainID],
        ['Wallet', record.details.wallet || record.value],
        ['Owner', record.details.owner],
        ['Wallet ID', record.value],
      ].forEach(function (item) {
        if (!item[1]) return;
        var cell = document.createElement('div');
        var key = document.createElement('span');
        var value = document.createElement('span');
        cell.className = 'admin-rich-preview-item';
        key.className = 'admin-rich-preview-key';
        value.className = 'admin-rich-preview-value';
        key.textContent = item[0];
        value.textContent = item[1];
        value.title = item[1];
        cell.appendChild(key);
        cell.appendChild(value);
        grid.appendChild(cell);
      });
      preview.appendChild(grid);
    }
  });

  document.addEventListener('click', function (event) {
    controls.forEach(function (control) {
      if (!control.root.contains(event.target) && !control.menu.contains(event.target)) control.close();
    });
  });

  document.addEventListener('keydown', function (event) {
    if (event.key !== 'Escape') return;
    controls.forEach(function (control) {
      control.close();
    });
  });
}

function initRecoverFundsBalance() {
  var form = document.getElementById('recover-form') || document.getElementById('sweep-form');
  if (!form) return;

  var walletSelect = document.getElementById('recover-source-wallet');
  var chainSelect = document.getElementById('recover-chain-select');
  var assetSelect = form.querySelector('select[name="asset"]');
  var amountInput = document.getElementById('recover-amount-raw');
  var maxButton = document.getElementById('recover-max-button');
  var balanceDisplay = document.getElementById('recover-balance-display');
  var balanceRaw = document.getElementById('recover-balance-raw');
  var liveBalanceDisplay = document.getElementById('recover-live-balance-display');
  var liveBalanceRaw = document.getElementById('recover-live-balance-raw');
  var liveRefreshButton = document.getElementById('recover-live-refresh-button');
  var liveExplorerLink = document.getElementById('recover-live-explorer-link');
  var balanceState = document.getElementById('recover-balance-state');
  if (!walletSelect || !assetSelect || !amountInput || !maxButton || !balanceDisplay || !balanceRaw || !liveBalanceDisplay || !liveBalanceRaw || !liveRefreshButton || !balanceState) return;

  var balances = {};
  document.querySelectorAll('[data-recover-balance]').forEach(function (node) {
    var walletID = compactText(node.getAttribute('data-wallet-id') || '');
    var assetKey = normalizeAssetKey(node.getAttribute('data-asset-key') || '');
    if (!walletID || !assetKey) return;
    balances[walletID + '::' + assetKey] = {
      chain: compactText(node.getAttribute('data-chain') || ''),
      symbol: compactText(node.getAttribute('data-symbol') || ''),
      available: compactText(node.getAttribute('data-available') || '0'),
      availableRaw: compactText(node.getAttribute('data-available-raw') || '0'),
      locked: compactText(node.getAttribute('data-locked') || ''),
      lockedRaw: compactText(node.getAttribute('data-locked-raw') || '0'),
    };
  });

  var suppressRecoverAssetNavigate = false;

  function selectedAssetOption() {
    return assetSelect.options[assetSelect.selectedIndex] || null;
  }

  function selectedRecoverChainValue() {
    return chainSelect ? compactText(chainSelect.value || '') : '';
  }

  function selectedAssetKey() {
    var option = selectedAssetOption();
    if (!option || !option.value) return '';
    return normalizeAssetKey(option.getAttribute('data-balance-key') || option.value);
  }

  function selectedAssetSymbol() {
    var option = selectedAssetOption();
    if (!option || !option.value) return '';
    return compactText(option.getAttribute('data-primary') || option.textContent || '');
  }

  function selectedAssetIsNative() {
    var option = selectedAssetOption();
    if (!option || !option.value) return false;
    return option.getAttribute('data-native') === 'true';
  }

  function recoverableRawForBalance(balance) {
    if (!balance) return '';
    if (isPositiveIntegerString(balance.availableRaw)) return balance.availableRaw;
    if (isPositiveIntegerString(balance.lockedRaw)) return balance.lockedRaw;
    return '';
  }

  function smallerPositiveIntegerString(left, right) {
    if (!isPositiveIntegerString(left)) return isPositiveIntegerString(right) ? right : '';
    if (!isPositiveIntegerString(right)) return left;
    return compareIntegerStrings(left, right) <= 0 ? left : right;
  }

  function notifyRecoverAssetSelectChanged() {
    suppressRecoverAssetNavigate = true;
    assetSelect.dispatchEvent(new Event('change', { bubbles: true }));
    suppressRecoverAssetNavigate = false;
  }

  function syncRecoverAssetOptions() {
    if (!chainSelect) return;

    var chainValue = selectedRecoverChainValue();
    var hasChain = !!chainValue;
    var selectedAllowed = false;
    var visibleCount = 0;

    assetSelect.disabled = !hasChain;
    Array.prototype.slice.call(assetSelect.options).forEach(function (option) {
      if (!option.value) {
        option.hidden = false;
        option.disabled = false;
        option.textContent = hasChain ? 'Varlık seçin' : 'Önce ağ seçin';
        return;
      }
      var allowed = hasChain && compactText(option.getAttribute('data-chain-id') || '') === chainValue;
      option.hidden = !allowed;
      option.disabled = !allowed;
      if (allowed) {
        visibleCount += 1;
        if (option.value === assetSelect.value) selectedAllowed = true;
      }
    });

    if (!selectedAllowed) {
      assetSelect.value = '';
    }
    assetSelect.setAttribute('data-placeholder', hasChain ? (visibleCount ? 'Varlık seçin' : 'Bu ağda varlık yok') : 'Önce ağ seçin');
    notifyRecoverAssetSelectChanged();
  }

  function syncRecoverSourceWalletOptions() {
    var assetKey = selectedAssetKey();
    var hasAsset = !!assetKey;
    var selectedAllowed = false;
    var visibleCount = 0;

    walletSelect.disabled = !hasAsset;
    Array.prototype.slice.call(walletSelect.options).forEach(function (option) {
      if (!option.value) {
        option.hidden = false;
        option.disabled = false;
        return;
      }
      var balance = balances[option.value + '::' + assetKey];
      var allowed = hasAsset && balance && (isPositiveIntegerString(balance.availableRaw) || isPositiveIntegerString(balance.lockedRaw));
      option.hidden = !allowed;
      option.disabled = !allowed;
      if (allowed) {
        visibleCount += 1;
        if (option.value === walletSelect.value) selectedAllowed = true;
      }
    });

    if (!selectedAllowed) {
      walletSelect.value = '';
    }
    walletSelect.setAttribute('data-placeholder', hasAsset ? (visibleCount ? 'Bakiyeli kaynak cüzdan seçin' : 'Bu varlık için bakiyeli cüzdan yok') : (chainSelect ? 'Önce ağı ve varlığı seçin' : 'Önce varlık seçin'));
    walletSelect.dispatchEvent(new Event('change', { bubbles: true }));
  }

  function recoverPathSelection() {
    var match = window.location.pathname.match(/^\/admin\/recover(?:\/([^/?#]+))?(?:\/([^/?#]+))?/);
    var decodePathPart = function (value) {
      try {
        return value ? decodeURIComponent(value) : '';
      } catch (err) {
        return value || '';
      }
    };
    return {
      chain: match && match[1] ? decodePathPart(match[1]) : '',
      asset: match && match[2] ? decodePathPart(match[2]) : '',
    };
  }

  function recoverAssetPathValue(assetValue) {
    assetValue = compactText(assetValue || '');
    if (!assetValue || assetValue.indexOf('|') < 0) return '';
    var parts = assetValue.split('|');
    var chain = compactText(parts.shift() || '');
    var identifier = compactText(parts.join('|') || '');
    if (!chain || !identifier) return '';
    return encodeURIComponent(chain) + '/' + encodeURIComponent(identifier);
  }

  function navigateToRecoverChain() {
    if (!chainSelect) return false;

    var chainValue = selectedRecoverChainValue();
    var base = compactText(chainSelect.getAttribute('data-recover-chain-url') || assetSelect.getAttribute('data-recover-asset-url') || '');
    if (!base) return false;

    var params = new URLSearchParams(window.location.search || '');
    var pathSelection = recoverPathSelection();
    var currentChain = pathSelection.chain || params.get('chain') || '';
    var currentAsset = params.get('asset') || '';
    var currentAssetChain = currentAsset.indexOf('|') > 0 ? currentAsset.split('|')[0] : '';
    if (chainValue && chainValue === currentChain) return false;
    if (currentAsset && chainValue === currentAssetChain) return false;

    var nextURL = new URL(base, window.location.origin);
    if (chainValue) {
      nextURL.pathname = nextURL.pathname.replace(/\/$/, '') + '/' + encodeURIComponent(chainValue);
    }
    var limit = params.get('limit') || '';
    if (limit) {
      nextURL.searchParams.set('limit', limit);
    }
    window.location.href = nextURL.pathname + nextURL.search;
    return true;
  }

  function navigateToRecoverAsset() {
    var option = selectedAssetOption();
    var assetValue = option && option.value ? option.value : '';
    var base = compactText(assetSelect.getAttribute('data-recover-asset-url') || '');
    if (!base) return false;

    var params = new URLSearchParams(window.location.search || '');
    var pathSelection = recoverPathSelection();
    var currentAsset = params.get('asset') || '';
    if (!currentAsset && assetValue && assetValue === (pathSelection.chain + '|' + pathSelection.asset)) return false;
    if (assetValue === currentAsset) return false;

    var nextURL = new URL(base, window.location.origin);
    if (assetValue) {
      var pathValue = recoverAssetPathValue(assetValue);
      if (pathValue) {
        nextURL.pathname = nextURL.pathname.replace(/\/$/, '') + '/' + pathValue;
      } else {
        nextURL.searchParams.set('asset', assetValue);
      }
    }
    var limit = params.get('limit') || '';
    if (limit) {
      nextURL.searchParams.set('limit', limit);
    }
    window.location.href = nextURL.pathname + nextURL.search;
    return true;
  }

  function updateRecoverBalance() {
    var walletID = compactText(walletSelect.value || '');
    var assetKey = selectedAssetKey();
    var symbol = selectedAssetSymbol();
    maxButton.disabled = true;
    liveRefreshButton.disabled = true;
    maxButton.removeAttribute('data-max-raw');
    resetRecoverLiveBalance('Zincir bakiyesi · -', 'Raw: -');

    if (!walletID || !assetKey) {
      balanceDisplay.textContent = 'Cüzdan ve varlık seçin';
      balanceRaw.textContent = 'Raw: -';
      balanceState.textContent = 'Bekliyor';
      return;
    }

    liveRefreshButton.disabled = false;
    resetRecoverLiveBalance('Zincir bakiyesi · Refresh ile oku', 'Raw: -');
    var balance = balances[walletID + '::' + assetKey] || {
      chain: '',
      symbol: symbol,
      available: '0',
      availableRaw: '0',
      locked: '',
      lockedRaw: '0',
    };
    var label = balance.symbol || symbol || 'Asset';
    balanceDisplay.textContent = balance.available + ' ' + label;
    balanceRaw.textContent = 'Raw: ' + balance.availableRaw + (balance.locked ? ' · Kilitli · ' + balance.locked : '');

    if (isPositiveIntegerString(balance.availableRaw)) {
      if (selectedAssetIsNative()) {
        balanceState.textContent = 'Ücreti hesaplamak için yenileyin';
        return;
      }
      balanceState.textContent = 'Kullanılabilir';
      maxButton.disabled = false;
      maxButton.setAttribute('data-max-raw', balance.availableRaw);
      return;
    }

    if (isPositiveIntegerString(balance.lockedRaw)) {
      if (selectedAssetIsNative()) {
        balanceState.textContent = 'Kilitli tutarın ücretini hesaplamak için yenileyin';
        return;
      }
      balanceState.textContent = 'Toplama için ayrılan bakiye kullanılabilir';
      maxButton.disabled = false;
      maxButton.setAttribute('data-max-raw', balance.lockedRaw);
      return;
    }

    balanceState.textContent = 'Bakiye yok';
  }

  var liveBalanceRequestID = 0;

  function resetRecoverLiveBalance(display, raw) {
    liveBalanceDisplay.textContent = display;
    liveBalanceRaw.textContent = raw;
    if (liveExplorerLink) {
      liveExplorerLink.hidden = true;
      liveExplorerLink.removeAttribute('href');
    }
  }

  function fetchRecoverLiveBalance() {
    var walletID = compactText(walletSelect.value || '');
    var option = selectedAssetOption();
    var assetValue = option && option.value ? option.value : '';
    var requestID = liveBalanceRequestID + 1;
    liveBalanceRequestID = requestID;

    if (!walletID || !assetValue) {
      resetRecoverLiveBalance('Zincir bakiyesi · -', 'Raw: -');
      liveRefreshButton.disabled = true;
      return;
    }

    liveRefreshButton.disabled = true;
    resetRecoverLiveBalance('Zincir bakiyesi · sorgulanıyor...', 'Raw: -');
    var params = new URLSearchParams();
    params.set('wallet_id', walletID);
    params.set('asset', assetValue);

    fetch('/admin/recover/live-balance?' + params.toString(), {
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
    })
      .then(function (response) {
        return response.json().then(function (payload) {
          if (!response.ok || !payload || payload.result !== 'success') {
            throw new Error((payload && payload.message) || 'Canlı bakiye okunamadı');
          }
          return payload;
        });
      })
      .then(function (payload) {
        if (requestID !== liveBalanceRequestID) return;
        var symbol = compactText(payload.symbol || selectedAssetSymbol() || 'Asset');
        var formatted = compactText(payload.balance || '');
        var raw = compactText(payload.balance_raw || '0');
        var address = compactText(payload.address || '');
        var explorerURL = compactText(payload.explorer_url || '');
        var feeRaw = compactText(payload.network_fee_raw || '0');
        var feeError = compactText(payload.network_fee_error || '');
        var transferableRaw = compactText(payload.transferable_raw || '0');
        var feeText = isPositiveIntegerString(feeRaw) ? ' · Ağ ücreti · ' + feeRaw : (feeError ? ' · Ücret alınamadı' : '');
        var transferableText = isPositiveIntegerString(transferableRaw) ? ' · Net raw: ' + transferableRaw : '';
        resetRecoverLiveBalance('Zincir bakiyesi · ' + formatted + ' ' + symbol, 'Raw: ' + raw + feeText + transferableText + (address ? ' · ' + address : ''));
        if (liveExplorerLink && explorerURL) {
          liveExplorerLink.href = explorerURL;
          liveExplorerLink.hidden = false;
        }
        var assetKey = selectedAssetKey();
        var balance = balances[walletID + '::' + assetKey];
        var recoverableRaw = recoverableRawForBalance(balance);
        if (selectedAssetIsNative() && balance && isPositiveIntegerString(recoverableRaw)) {
          var grossMaxRaw = smallerPositiveIntegerString(recoverableRaw, raw);
          maxButton.disabled = true;
          maxButton.removeAttribute('data-max-raw');
          if (isPositiveIntegerString(feeRaw) && compareIntegerStrings(grossMaxRaw, feeRaw) > 0) {
            maxButton.disabled = false;
            maxButton.setAttribute('data-max-raw', grossMaxRaw);
            balanceState.textContent = isPositiveIntegerString(balance.availableRaw) ? 'Ücret sonrası kullanılabilir' : 'Kilitli bakiye aktarılabilir';
            balanceRaw.textContent = 'Raw: ' + balance.availableRaw + (balance.locked ? ' · Kilitli · ' + balance.locked : '') + ' · En fazla · ' + grossMaxRaw + ' · Ağ ücreti · ' + feeRaw + ' · Net transfer raw: ' + subtractIntegerStrings(grossMaxRaw, feeRaw);
          } else {
            balanceState.textContent = 'Ağ ücreti sonrası bakiye kalmıyor';
          }
        }
        liveRefreshButton.disabled = false;
      })
      .catch(function (error) {
        if (requestID !== liveBalanceRequestID) return;
        resetRecoverLiveBalance('Zincir bakiyesi · okunamadı', compactText(error.message || 'Bilinmeyen hata'));
        liveRefreshButton.disabled = false;
      });
  }

  walletSelect.addEventListener('change', updateRecoverBalance);
  if (chainSelect) {
    chainSelect.addEventListener('change', function () {
      if (navigateToRecoverChain()) return;
      syncRecoverAssetOptions();
      syncRecoverSourceWalletOptions();
      updateRecoverBalance();
    });
  }
  assetSelect.addEventListener('change', function () {
    if (!suppressRecoverAssetNavigate && navigateToRecoverAsset()) return;
    syncRecoverSourceWalletOptions();
    updateRecoverBalance();
  });
  liveRefreshButton.addEventListener('click', fetchRecoverLiveBalance);
  maxButton.addEventListener('click', function () {
    var maxRaw = maxButton.getAttribute('data-max-raw') || '';
    if (!maxRaw) return;
    amountInput.value = maxRaw;
    amountInput.dispatchEvent(new Event('input', { bubbles: true }));
    amountInput.dispatchEvent(new Event('change', { bubbles: true }));
    amountInput.focus();
  });

  if (chainSelect) {
    syncRecoverAssetOptions();
  } else {
    syncRecoverSourceWalletOptions();
    updateRecoverBalance();
  }
}

function initAdminDataTables() {
  var tables = [];
  document.querySelectorAll('table[data-admin-table], .adm-wrap > table.adm-table').forEach(function (table) {
    if (tables.indexOf(table) === -1) tables.push(table);
  });

  tables.forEach(function (table, tableIndex) {
    if (table.getAttribute('data-admin-table-ready') === 'true') return;

    var isInteractiveTable = table.hasAttribute('data-admin-table');
    var tableID = compactText(table.id || '');
    if (!tableID) {
      tableID = 'admin-grid-' + (tableIndex + 1);
      table.id = tableID;
    }
    var tbody = table.tBodies[0];
    if (!tableID || !tbody) return;

    var rows = isInteractiveTable
      ? Array.prototype.slice.call(tbody.querySelectorAll('tr[data-admin-table-row]'))
      : Array.from(tbody.rows).filter(function (row) {
        return !row.hasAttribute('data-admin-table-empty') && !row.hasAttribute('data-admin-table-detail-for');
      });
    var emptyRow = tbody.querySelector('tr[data-admin-table-empty]');
    var detailRows;
    var searchInput = findAdminDataTableControl('data-admin-table-search', tableID);
    var countEl = findAdminDataTableControl('data-admin-table-count', tableID);
    var sortState = {
      column: -1,
      direction: 'none',
      type: 'text',
    };

    enhanceAdminGrid(table, tableID, rows, searchInput, countEl, isInteractiveTable);

    if (!isInteractiveTable) return;

    table.setAttribute('data-admin-table-ready', 'true');

    function render() {
      renderAdminDataTable(table, tbody, rows, detailRows, emptyRow, countEl, sortState, searchInput ? searchInput.value : '');
    }

    // The existing sort, search and detail handlers must all see the same rows.
    table._setAdminGridRows = function (nextRows, details) {
      rows = nextRows;
      detailRows = Object.create(null);
      details.forEach(function (row) {
        detailRows[row.dataset.adminTableDetailFor] = row;
      });
      rows.forEach(function (row, index) {
        row.dataset.adminTableIndex = String(index);
        if (!row.dataset.adminRowExpanded) row.dataset.adminRowExpanded = 'false';
        row.dataset.adminTableSearchValue = normalize((row.dataset.search || '') + ' ' + row.textContent);
      });
      render();
    };

    Array.prototype.slice.call(table.tHead ? table.tHead.querySelectorAll('th') : []).forEach(function (th, index) {
      var button = th.querySelector('.admin-sort-button[data-admin-sort]');
      if (!button) return;
      button.setAttribute('data-sort-direction', 'none');
      button.addEventListener('click', function () {
        var nextDirection = 'asc';
        if (sortState.column === index && sortState.direction === 'asc') {
          nextDirection = 'desc';
        }
        sortState = {
          column: index,
          direction: nextDirection,
          type: button.getAttribute('data-admin-sort') || 'text',
        };
        render();
      });
    });

    table.addEventListener('click', function (event) {
      handleAdminDataTableToggle(event, detailRows);
    });

    if (searchInput) searchInput.addEventListener('input', render);
    table._setAdminGridRows(rows, tbody.querySelectorAll('tr[data-admin-table-detail-for]'));
  });
}

function refreshMerchantGrid(currentTable, incomingTable) {
  var tbody = currentTable.tBodies[0];
  var incoming = incomingTable.tBodies[0];
  var wrap = currentTable.closest('.adm-wrap');
  var left = wrap && wrap.scrollLeft;
  var top = wrap && wrap.scrollTop;
  var focus = currentTable.contains(document.activeElement) && document.activeElement;
  var focusedRow = focus && focus.closest('tr');
  var selection = focus && typeof focus.selectionStart === 'number' &&
    [focus.selectionStart, focus.selectionEnd, focus.selectionDirection];

  function reconcile(attribute) {
    var selector = 'tr[' + attribute + ']';
    var existing = new Map();
    tbody.querySelectorAll(selector).forEach(function (row) {
      existing.set(row.getAttribute(attribute), row);
    });
    var updated = Array.from(incoming.querySelectorAll(selector), function (next) {
      var key = next.getAttribute(attribute);
      var row = existing.get(key);
      if (!row) return next;
      existing.delete(key);
      if (next.hasAttribute('data-search')) row.dataset.search = next.dataset.search;
      if (row.dataset.adminRowExpanded === 'true') {
        var toggle = next.querySelector('[data-admin-table-toggle]');
        if (toggle) {
          toggle.setAttribute('aria-expanded', 'true');
          toggle.dataset.expanded = 'true';
        }
      }
      patchLiveChildren(row, next);
      return row;
    });
    existing.forEach(function (row) { row.remove(); });
    return updated;
  }

  currentTable.querySelectorAll('thead th.is-grid-numeric').forEach(function (th) {
    markAdminGridColumnNumeric(incomingTable, th.cellIndex);
  });
  var rows = reconcile('data-admin-table-key');
  var details = reconcile('data-admin-table-detail-for');
  enhanceAdminGridRows(currentTable, rows, true);
  currentTable._setAdminGridRows(rows, details);
  if (focus && (!focus.isConnected || focusedRow?.hidden)) {
    // Do not keep an obsolete approve/reject control or focus another request.
    focus = focusedRow?.isConnected && !focusedRow.hidden ? focusedRow : wrap;
  }
  if (focus && focus !== document.activeElement) {
    focus.focus({ preventScroll: true });
    if (selection && focus.setSelectionRange) focus.setSelectionRange(...selection);
  }
  if (wrap) {
    wrap.scrollLeft = left;
    wrap.scrollTop = top;
  }
}

function renderAdminDataTable(table, tbody, rows, detailRows, emptyRow, countEl, sortState, query) {
  var normalizedQuery = normalize(query || '');
  var visibleCount = 0;
  var sortedRows = rows.slice();

  if (sortState.column >= 0 && sortState.direction !== 'none') {
    sortedRows.sort(function (left, right) {
      var comparison = compareAdminDataTableRows(left, right, sortState);
      if (comparison === 0) {
        return Number(left.dataset.adminTableIndex) - Number(right.dataset.adminTableIndex);
      }
      return sortState.direction === 'desc' ? -comparison : comparison;
    });
  }

  var cursor = tbody.firstElementChild;
  function place(row) {
    if (row === cursor) cursor = cursor.nextElementSibling;
    else tbody.insertBefore(row, cursor);
  }

  var tabStop;
  sortedRows.forEach(function (row) {
    place(row);
    var key = row.getAttribute('data-admin-table-key') || '';
    var detailRow = key ? detailRows[key] : null;
    if (detailRow) place(detailRow);

    var searchValue = row.getAttribute('data-admin-table-search-value') || '';
    var hidden = normalizedQuery !== '' && searchValue.indexOf(normalizedQuery) === -1;
    row.hidden = hidden;
    if (detailRow) {
      detailRow.hidden = hidden || row.getAttribute('data-admin-row-expanded') !== 'true';
    }
    row.tabIndex = -1;
    if (!hidden) {
      if (!tabStop || row.dataset.gridSelected === 'true') tabStop = row;
      row.dataset.gridRowParity = visibleCount % 2 === 0 ? 'odd' : 'even';
      visibleCount += 1;
    }
  });
  if (tabStop) tabStop.tabIndex = 0;

  if (emptyRow) {
    emptyRow.hidden = visibleCount > 0;
  }

  updateAdminDataTableCount(countEl, visibleCount, rows.length, normalizedQuery !== '');
  updateAdminDataTableSortControls(table, sortState);
}

function enhanceAdminGrid(table, tableID, rows, searchInput, countEl, isInteractiveTable) {
  if (!table || table.getAttribute('data-admin-grid-ready') === 'true') return;
  table.setAttribute('data-admin-grid-ready', 'true');
  table.classList.add('kewl-grid-table');

  var wrap = table.closest('.adm-wrap');
  if (wrap) {
    wrap.classList.add('kewl-grid');
    wrap.setAttribute('data-grid-component', 'kewl-grid');
    wrap.setAttribute('data-grid-table', tableID);
    wrap.setAttribute('tabindex', '0');
    enhanceAdminGridPagination(wrap, tableID);
    enhanceAdminGridScrollState(wrap);
  }

  var toolbar = searchInput ? searchInput.closest('.admin-data-toolbar') : null;
  if (!toolbar && countEl) toolbar = countEl.closest('.admin-data-toolbar');
  if (toolbar) {
    toolbar.classList.add('kewl-grid-toolbar');
    toolbar.setAttribute('data-grid-toolbar', tableID);
    enhanceAdminGridToolbar(toolbar, table);
  }

  enhanceAdminGridHeaders(table);
  enhanceAdminGridRows(table, rows, isInteractiveTable);
}

function enhanceAdminGridPagination(wrap, tableID) {
  if (!wrap || wrap.getAttribute('data-grid-pagination-ready') === 'true') return;

  var pagerShell = null;
  var pager = null;
  var next = wrap.nextElementSibling;
  if (next) {
    if (next.classList && next.classList.contains('pg')) {
      pagerShell = next;
      pager = next;
    } else if (next.querySelector) {
      pager = next.querySelector('.pg');
      if (pager) pagerShell = next;
    }
  }

  if (!pagerShell || !pager) return;

  wrap.classList.add('has-grid-pagination');
  wrap.setAttribute('data-grid-pagination-ready', 'true');
  pagerShell.classList.add('kewl-grid-pagination');
  pagerShell.setAttribute('data-grid-pagination', tableID || '');
  pager.classList.add('kewl-grid-pagination-controls');
  if (!pager.getAttribute('aria-label')) {
    pager.setAttribute('aria-label', 'Sayfalama');
  }
}

function enhanceAdminGridToolbar(toolbar, table) {
  if (toolbar.getAttribute('data-grid-toolbar-ready') === 'true') return;
  toolbar.setAttribute('data-grid-toolbar-ready', 'true');
  toolbar.setAttribute('aria-label', table.getAttribute('data-grid-title') || 'Data grid araçları');
}

function enhanceAdminGridHeaders(table) {
  Array.prototype.slice.call(table.tHead ? table.tHead.querySelectorAll('th') : []).forEach(function (th, index) {
    if (!th.getAttribute('scope')) th.setAttribute('scope', 'col');
    th.setAttribute('data-grid-column-index', String(index));
    var sortButton = th.querySelector('.admin-sort-button[data-admin-sort]');
    var sortType = sortButton ? sortButton.getAttribute('data-admin-sort') : '';
    if (sortType) {
      th.setAttribute('data-grid-column-type', sortType);
      if (sortType === 'number') {
        th.classList.add('is-grid-numeric');
        markAdminGridColumnNumeric(table, index);
      }
    }
    if (!th.querySelector('.kewl-grid-resize-handle')) {
      var handle = document.createElement('span');
      handle.className = 'kewl-grid-resize-handle';
      handle.setAttribute('role', 'separator');
      handle.setAttribute('aria-orientation', 'vertical');
      handle.setAttribute('aria-hidden', 'true');
      handle.addEventListener('pointerdown', function (event) {
        startAdminGridColumnResize(event, table, th);
      });
      th.appendChild(handle);
    }
  });
}

function markAdminGridColumnNumeric(table, index) {
  Array.prototype.slice.call(table.tBodies || []).forEach(function (tbody) {
    Array.prototype.slice.call(tbody.rows || []).forEach(function (row) {
      if (row.hasAttribute('data-admin-table-detail-for') || row.hasAttribute('data-admin-table-empty')) return;
      var cell = row.cells[index];
      if (cell) cell.classList.add('is-grid-numeric');
    });
  });
}

function enhanceAdminGridScrollState(wrap) {
  if (!wrap || wrap.getAttribute('data-grid-scroll-ready') === 'true') return;
  wrap.setAttribute('data-grid-scroll-ready', 'true');

  var update = function () {
    var maxLeft = Math.max(0, wrap.scrollWidth - wrap.clientWidth);
    var maxTop = Math.max(0, wrap.scrollHeight - wrap.clientHeight);
    wrap.setAttribute('data-grid-can-scroll-x', maxLeft > 2 ? 'true' : 'false');
    wrap.setAttribute('data-grid-can-scroll-y', maxTop > 2 ? 'true' : 'false');
    wrap.setAttribute('data-grid-at-left', wrap.scrollLeft <= 1 ? 'true' : 'false');
    wrap.setAttribute('data-grid-at-right', wrap.scrollLeft >= maxLeft - 1 ? 'true' : 'false');
    wrap.setAttribute('data-grid-at-top', wrap.scrollTop <= 1 ? 'true' : 'false');
    wrap.setAttribute('data-grid-at-bottom', wrap.scrollTop >= maxTop - 1 ? 'true' : 'false');
  };

  var frame = 0;
  var scheduleUpdate = function () {
    if (frame) return;
    frame = requestAnimationFrame(function () {
      frame = 0;
      update();
    });
  };

  wrap.addEventListener('scroll', scheduleUpdate, { passive: true });
  window.addEventListener('resize', scheduleUpdate);
  var observer = null;
  if (typeof ResizeObserver === 'function') {
    observer = new ResizeObserver(scheduleUpdate);
    observer.observe(wrap);
    var table = wrap.querySelector(':scope > table');
    if (table) observer.observe(table);
    wrap._adminGridResizeObserver = observer;
  }
  wrap._adminGridCleanup = function () {
    wrap.removeEventListener('scroll', scheduleUpdate);
    window.removeEventListener('resize', scheduleUpdate);
    if (observer) observer.disconnect();
    if (frame) cancelAnimationFrame(frame);
    frame = 0;
  };
  scheduleUpdate();
}

function startAdminGridColumnResize(event, table, th) {
  if (event.button !== 0) return;
  event.preventDefault();
  event.stopPropagation();

  var startX = event.clientX;
  var startWidth = th.getBoundingClientRect().width;
  var minWidth = Number(th.getAttribute('data-grid-min-width') || 96);
  table.classList.add('is-resizing-column');

  function onMove(moveEvent) {
    var nextWidth = Math.max(minWidth, startWidth + moveEvent.clientX - startX);
    th.style.width = Math.round(nextWidth) + 'px';
  }

  function onUp() {
    table.classList.remove('is-resizing-column');
    document.removeEventListener('pointermove', onMove);
    document.removeEventListener('pointerup', onUp);
  }

  document.addEventListener('pointermove', onMove);
  document.addEventListener('pointerup', onUp);
}

function enhanceAdminGridRows(table, rows, isInteractiveTable) {
  var labels = Array.from(table.tHead ? table.tHead.querySelectorAll('th') : [], function (th) {
    var label = th.cloneNode(true);
    label.querySelectorAll('[aria-hidden="true"], svg, .admin-sort-indicator').forEach(function (icon) { icon.remove(); });
    return compactText(label.textContent);
  });
  rows.forEach(function (row, index) {
    if (row.matches('[data-payment-detail], [data-admin-table-detail-for], [data-admin-table-empty]') || row.querySelector(':scope > [colspan]')) return;
    row.classList.add('kewl-grid-row');
    Array.from(row.cells).forEach(function (cell, column) {
      if (labels[column]) cell.dataset.label = labels[column];
    });
    if (!isInteractiveTable) {
      row.dataset.gridRowParity = index % 2 === 0 ? 'odd' : 'even';
      return;
    }
    if (row.hasAttribute('data-admin-table-index')) return;
    row.addEventListener('click', function () {
      selectAdminGridRow(table, row);
    });
    row.addEventListener('keydown', function (event) {
      handleAdminGridRowKeydown(event, table, row);
    });
  });
}

function selectAdminGridRow(table, row) {
  table.querySelectorAll('.kewl-grid-row:is([data-grid-selected="true"], [tabindex="0"])').forEach(function (selected) {
    selected.setAttribute('data-grid-selected', 'false');
    selected.setAttribute('tabindex', '-1');
  });
  row.setAttribute('data-grid-selected', 'true');
  row.setAttribute('tabindex', '0');
}

function handleAdminGridRowKeydown(event, table, row) {
  if (event.target !== row || event.defaultPrevented) return;
  if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return;
  var visibleRows = Array.prototype.slice.call(table.querySelectorAll('.kewl-grid-row')).filter(function (candidate) {
    return !candidate.hidden;
  });
  var index = visibleRows.indexOf(row);
  var next = visibleRows[index + (event.key === 'ArrowDown' ? 1 : -1)];
  if (!next) return;
  event.preventDefault();
  selectAdminGridRow(table, next);
  next.focus({ preventScroll: true });
  next.scrollIntoView({ block: 'nearest', inline: 'nearest' });
}

function handleAdminDataTableToggle(event, detailRows) {
  var button = event.target.closest('[data-admin-table-toggle]');
  if (!button) return;

  var row = button.closest('tr[data-admin-table-row]');
  if (!row) return;

  var key = button.getAttribute('data-admin-table-toggle') || row.getAttribute('data-admin-table-key') || '';
  var detailRow = key ? detailRows[key] : null;
  if (!detailRow) return;

  var expanded = row.getAttribute('data-admin-row-expanded') !== 'true';
  row.setAttribute('data-admin-row-expanded', expanded ? 'true' : 'false');
  button.setAttribute('aria-expanded', expanded ? 'true' : 'false');
  button.setAttribute('data-expanded', expanded ? 'true' : 'false');
  detailRow.hidden = row.hidden || !expanded;
}

function compareAdminDataTableRows(left, right, sortState) {
  var leftValue = adminDataTableCellValue(left, sortState.column);
  var rightValue = adminDataTableCellValue(right, sortState.column);
  if (sortState.type === 'number') {
    return compareIntegerStrings(leftValue, rightValue);
  }
  return normalize(leftValue).localeCompare(normalize(rightValue), 'tr', {
    numeric: true,
    sensitivity: 'base',
  });
}

function adminDataTableCellValue(row, column) {
  var cell = row.children[column];
  if (!cell) return '';
  var value = cell.getAttribute('data-sort-value');
  if (value === null) value = cell.textContent || '';
  return compactText(value);
}

function updateAdminDataTableSortControls(table, sortState) {
  Array.prototype.slice.call(table.tHead ? table.tHead.querySelectorAll('th') : []).forEach(function (th, index) {
    var button = th.querySelector('.admin-sort-button[data-admin-sort]');
    var direction = index === sortState.column ? sortState.direction : 'none';
    if (direction === 'none') th.removeAttribute('aria-sort');
    else th.setAttribute('aria-sort', direction === 'asc' ? 'ascending' : 'descending');
    if (button) {
      button.setAttribute('data-sort-direction', direction);
    }
  });
}

function updateAdminDataTableCount(countEl, visibleCount, totalCount, filtered) {
  if (!countEl) return;
  var unit = compactText(countEl.getAttribute('data-label') || 'asset');
  var serverTotal = parseInt(countEl.getAttribute('data-total') || '', 10);
  var label = visibleCount + ' ' + unit;
  if (!filtered && Number.isFinite(serverTotal) && serverTotal > totalCount) {
    label = visibleCount + ' / ' + serverTotal + ' ' + unit;
  }
  if (filtered && totalCount !== visibleCount) {
    label = visibleCount + ' / ' + totalCount + ' ' + unit;
  }
  countEl.textContent = label;
}

function findAdminDataTableControl(attribute, tableID) {
  var nodes = document.querySelectorAll('[' + attribute + ']');
  for (var i = 0; i < nodes.length; i += 1) {
    if (nodes[i].getAttribute(attribute) === tableID) {
      return nodes[i];
    }
  }
  return null;
}

function compareIntegerStrings(left, right) {
  var a = normalizeIntegerString(left);
  var b = normalizeIntegerString(right);

  if (typeof BigInt === 'function') {
    try {
      var leftBig = BigInt(a);
      var rightBig = BigInt(b);
      if (leftBig < rightBig) return -1;
      if (leftBig > rightBig) return 1;
      return 0;
    } catch (error) {
      // Fall through to string comparison for environments without full BigInt parsing.
    }
  }

  var aNegative = a.charAt(0) === '-';
  var bNegative = b.charAt(0) === '-';
  if (aNegative !== bNegative) return aNegative ? -1 : 1;

  var aValue = aNegative ? a.slice(1) : a;
  var bValue = bNegative ? b.slice(1) : b;
  var comparison = 0;
  if (aValue.length !== bValue.length) {
    comparison = aValue.length < bValue.length ? -1 : 1;
  } else if (aValue < bValue) {
    comparison = -1;
  } else if (aValue > bValue) {
    comparison = 1;
  }
  return aNegative ? -comparison : comparison;
}

function subtractIntegerStrings(left, right) {
  var a = normalizeIntegerString(left);
  var b = normalizeIntegerString(right);
  if (compareIntegerStrings(a, b) <= 0) return '0';

  if (typeof BigInt === 'function') {
    try {
      return String(BigInt(a) - BigInt(b));
    } catch (error) {
      // Fall through to manual subtraction for environments without full BigInt parsing.
    }
  }

  var carry = 0;
  var out = '';
  var i = a.length - 1;
  var j = b.length - 1;
  for (; i >= 0; i -= 1, j -= 1) {
    var leftDigit = Number(a.charAt(i)) - carry;
    var rightDigit = j >= 0 ? Number(b.charAt(j)) : 0;
    if (leftDigit < rightDigit) {
      leftDigit += 10;
      carry = 1;
    } else {
      carry = 0;
    }
    out = String(leftDigit - rightDigit) + out;
  }
  out = out.replace(/^0+/, '');
  return out || '0';
}

function normalizeIntegerString(value) {
  var raw = compactText(value);
  if (!/^-?[0-9]+$/.test(raw)) return '0';
  var negative = raw.charAt(0) === '-';
  if (negative) raw = raw.slice(1);
  raw = raw.replace(/^0+/, '');
  if (raw === '') return '0';
  return negative ? '-' + raw : raw;
}

function normalizeAssetKey(value) {
  // Server keys are canonical. Only fold hexadecimal contracts when a
  // checksummed option value is used in place of the server key.
  var key = compactText(value);
  return /^\d+\|0x/i.test(key) ? key.toLowerCase() : key;
}

function isPositiveIntegerString(value) {
  var raw = compactText(value);
  return /^[0-9]+$/.test(raw) && raw.replace(/^0+/, '') !== '';
}

function readOption(option) {
  var text = compactText(option.textContent || '');
  var primary = option.getAttribute('data-primary') || text;
  var meta = option.getAttribute('data-meta') || '';
  var chip = option.getAttribute('data-chip') || '';
  var avatarSource = option.getAttribute('data-avatar') || primary;
  var logoURL = option.getAttribute('data-logo-url') || '';
  var group = compactText(option.getAttribute('data-group') || '');
  var search = [
    option.getAttribute('data-search') || '',
    option.value,
    text,
    primary,
    meta,
    chip,
  ].join(' ');

  return {
    value: option.value,
    primary: compactText(primary),
    meta: compactText(meta),
    chip: compactText(chip),
    group: group,
    avatar: initials(avatarSource),
    logoURL: compactText(logoURL),
    search: normalize(search),
    details: {
      domain: compactText(option.getAttribute('data-detail-domain') || ''),
      domainID: compactText(option.getAttribute('data-detail-domain-id') || ''),
      merchant: compactText(option.getAttribute('data-detail-merchant') || ''),
      wallet: compactText(option.getAttribute('data-detail-wallet') || ''),
      owner: compactText(option.getAttribute('data-detail-owner') || ''),
      kind: compactText(option.getAttribute('data-detail-kind') || ''),
    },
  };
}

function renderRichAvatar(node, record) {
  if (!node) return;
  node.textContent = '';
  var logoURL = record ? compactText(record.logoURL || '') : '';
  if (logoURL) {
    var img = document.createElement('img');
    img.src = logoURL;
    img.alt = '';
    img.loading = 'lazy';
    img.decoding = 'async';
    node.appendChild(img);
    return;
  }
  node.textContent = record && record.avatar ? record.avatar : '?';
}

function shouldEnhanceSelect(select) {
  if (!select || select.multiple || select.closest('.admin-rich-select')) return false;
  if (select.classList.contains('admin-native-select-hidden')) return false;
  if (select.getAttribute('data-native-select') === 'true') return false;
  if (select.getAttribute('data-rich-select-ready') === 'true') return true;
  var options = Array.prototype.slice.call(select.options || []);
  if (options.length === 0) return false;
  return Boolean(
    select.hasAttribute('data-rich-select') ||
    select.closest('.admin-vscode-body') ||
    select.closest('.merchant-workbench') ||
    select.closest('.merchant-modal-form')
  );
}

function inferRichSelectKind(select) {
  var key = normalize([select.name, select.id].join(' '));
  if (key.indexOf('wallet') !== -1) return 'wallet';
  if (key === 'asset' || key.indexOf(' asset') !== -1 || key.indexOf('symbol') !== -1) return 'asset';
  return 'default';
}

function isCompactSelect(select) {
  var className = select.getAttribute('class') || '';
  var key = normalize([select.name, select.id].join(' '));
  return className.indexOf('min-h-9') !== -1 ||
    key === 'status' ||
    key.indexOf('status') !== -1 ||
    key.indexOf('merchant_id') !== -1;
}

function selectPlaceholder(select) {
  var emptyOption = Array.prototype.slice.call(select.options || []).find(function (option) {
    return !option.value;
  });
  if (emptyOption && compactText(emptyOption.textContent)) {
    return compactText(emptyOption.textContent);
  }
  var label = select.closest('label');
  if (label) {
    var clone = label.cloneNode(true);
    Array.prototype.slice.call(clone.querySelectorAll('select, input, textarea, button, .admin-rich-select')).forEach(function (node) {
      node.remove();
    });
    var labelText = compactText(clone.textContent);
    if (labelText) return labelText;
  }
  return 'Seç';
}

function compactText(value) {
  return String(value || '').replace(/\s+/g, ' ').trim();
}

function normalize(value) {
  return compactText(value).toLocaleLowerCase('tr-TR');
}

function initials(value) {
  var words = compactText(value).split(/[\s._/-]+/).filter(Boolean);
  if (words.length === 0) return '?';
  if (words.length === 1) return words[0].slice(0, 3).toUpperCase();
  return (words[0][0] + words[1][0]).toUpperCase();
}

function focusFirstOption() {
  var first = document.querySelector('.admin-rich-select[data-open="true"] .admin-rich-option');
  if (first) first.focus();
}

function focusSiblingOption(current, direction) {
  var options = Array.prototype.slice.call(current.parentNode.querySelectorAll('.admin-rich-option'));
  var index = options.indexOf(current);
  var next = options[index + direction];
  if (!next && direction > 0) next = options[0];
  if (!next && direction < 0) next = options[options.length - 1];
  if (next) next.focus();
}
