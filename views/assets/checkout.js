document.addEventListener('DOMContentLoaded', function () {
  document.body.classList.add('checkout-ready');

  var countdowns = Array.prototype.slice.call(document.querySelectorAll('[data-countdown-unix]'));
  var expiresAt = 0;

  countdowns.forEach(function (node) {
    var value = Number(node.getAttribute('data-countdown-unix'));
    if (Number.isFinite(value) && value > expiresAt) {
      expiresAt = value;
    }
  });

  function setCountdownText(node, text) {
    var target = node.querySelector('span') || node;
    target.innerText = text;
  }

  function tick() {
    if (!expiresAt) {
      return;
    }

    var remaining = Math.max(0, expiresAt - Date.now());
    var totalSeconds = Math.floor(remaining / 1000);
    var minutes = Math.floor(totalSeconds / 60);
    var seconds = totalSeconds % 60;
    var text = String(minutes).padStart(2, '0') + ':' + String(seconds).padStart(2, '0');

    countdowns.forEach(function (node) {
      if (node.hasAttribute('data-progress-fill')) {
        var startedAt = Number(node.dataset.startUnix);
        if (!(startedAt > 0 && startedAt < expiresAt)) return;
        var width = Math.max(0, 1 - remaining / (expiresAt - startedAt)) * 100;
        node.style.width = width + '%';
        node.style.background = remaining > 120000 ? 'var(--color-accent)' : remaining > 60000 ? '#f59e0b' : '#ef4444';
        return;
      }
      setCountdownText(node, text);
      if (remaining <= 0) {
        node.classList.add('is-expired');
      }
    });

    if (remaining <= 0) {
      // The pay page can still be confirming a transfer received on time.
      // Keep its socket open and let the status endpoint decide expiry.
      if (document.body.classList.contains('crypto-pay-page')) {
        document.dispatchEvent(new Event('checkout:deadline'));
      } else {
        window.location.reload();
      }
      return;
    }
    window.setTimeout(tick, 1000);
  }

  document.querySelectorAll('.crypto-order-id bdi').forEach(function (label) {
    var chars = Array.from(label.textContent);
    if (chars.length > 16) {
      label.textContent = chars.slice(0, 6).join('') + '…' + chars.slice(-5).join('');
    }
  });

  var copyTimers = new WeakMap();

  function copyText(text, button) {
    function markCopied() {
      if (!button) {
        return;
      }
      var original = button.getAttribute('data-copy-original-html') || button.innerHTML;
      var copiedLabel = document.documentElement.dataset.copied;
      button.setAttribute('data-copy-original-html', original);
      button.classList.add('is-copied');
      button.innerText = copiedLabel;
      window.clearTimeout(copyTimers.get(button));
      copyTimers.set(button, window.setTimeout(function () {
        button.innerHTML = original;
        button.classList.remove('is-copied');
      }, 1500));
    }

    function copyWithTextarea() {
      var textarea = document.createElement('textarea');
      textarea.value = text;
      textarea.setAttribute('readonly', '');
      textarea.style.position = 'fixed';
      textarea.style.opacity = '0';
      document.body.appendChild(textarea);
      textarea.focus();
      textarea.select();
      var copied = false;
      try {
        copied = document.execCommand('copy');
      } catch (err) {}
      document.body.removeChild(textarea);
      if (copied) {
        markCopied();
      }
    }

    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(markCopied).catch(copyWithTextarea);
      return;
    }

    copyWithTextarea();
  }

  document.querySelectorAll('[data-copy-target], [data-copy-value]').forEach(function (button) {
    button.addEventListener('click', function () {
      var value = button.getAttribute('data-copy-value');
      var targetID = button.getAttribute('data-copy-target');
      var target = targetID ? document.getElementById(targetID) : null;
      if (!value && target) {
        value = target.textContent.trim();
      }
      if (value) {
        copyText(value, button);
      }
    });
  });

  function isPlainNavigation(event, anchor) {
    return event.button === 0 &&
      !event.metaKey &&
      !event.ctrlKey &&
      !event.shiftKey &&
      !event.altKey &&
      !anchor.target &&
      !anchor.hasAttribute('download');
  }

  function navigateWithTransition(event, link, delay) {
    if (!isPlainNavigation(event, link)) {
      return;
    }
    var href = link.href;
    if (!href) {
      return;
    }
    event.preventDefault();
    document.body.classList.add('checkout-navigating');
    window.setTimeout(function () {
      window.location.assign(href);
    }, delay || 120);
  }

  function setupLanguageDialogs() {
    document.querySelectorAll('[data-language-dialog]').forEach(function (dialog) {
      var dialogID = dialog.id;
      var trigger = dialogID
        ? document.querySelector('[data-language-open][aria-controls="' + dialogID + '"]')
        : null;
      var closeButtons = dialog.querySelectorAll('[data-language-close]');
      var returnFocus = null;

      if (!trigger) {
        return;
      }

      var search = dialog.querySelector('[data-language-search]');
      var empty = dialog.querySelector('[data-language-empty]');
      var count = dialog.querySelector('[data-language-count]');
      var list = dialog.querySelector('.crypto-lang-options');
      var active = list.querySelector('[aria-current="page"]');
      if (active) list.prepend(active);
      var options = Array.from(dialog.querySelectorAll('[hreflang]'));

      function normalize(value) {
        return value.toLowerCase().normalize('NFD').replace(/[\u0300-\u036f]/g, '').replace(/ı/g, 'i');
      }

      // Search by native name, language tag and local names, without a
      // translation service or sending the checkout session to a third party.
      function prepareSearch() {
        var names = [];
        if (window.Intl && Intl.DisplayNames) {
          new Set([document.documentElement.lang, navigator.language, 'en']).forEach(function (lang) {
            try { names.push(new Intl.DisplayNames([lang], { type: 'language', fallback: 'none' })); } catch (e) {}
          });
        }
        options.forEach(function (option) {
          var nativeName = option.querySelector('.crypto-lang-name').textContent;
          var translations = names.map(function (display) {
            try { return display.of(option.lang); } catch (e) { return ''; }
          });
          option.dataset.search = normalize([nativeName, option.lang].concat(translations).join(' '));
          var localName = translations[0];
          if (localName && normalize(localName) !== normalize(nativeName)) {
            var subtitle = document.createElement('small');
            subtitle.lang = document.documentElement.lang;
            subtitle.dir = 'auto';
            subtitle.textContent = localName;
            option.appendChild(subtitle);
          }
        });
      }

      function filterLanguages() {
        var query = normalize(search.value.trim());
        var visible = 0;
        options.forEach(function (option) {
          option.hidden = !option.dataset.search.includes(query);
          if (!option.hidden) visible++;
        });
        if (count) count.textContent = visible;
        list.scrollTop = 0;
        empty.hidden = visible > 0;
      }

      search.addEventListener('input', filterLanguages);
      search.addEventListener('keydown', function (event) {
        if (event.isComposing || (event.key !== 'ArrowDown' && event.key !== 'Enter')) return;
        var matches = list.querySelectorAll('a:not([hidden])');
        if (!matches.length) return;
        event.preventDefault();
        if (event.key === 'Enter' && matches.length === 1) matches[0].click();
        else matches[0].focus();
      });
      function finishClose(restoreFocus) {
        trigger.setAttribute('aria-expanded', 'false');
        document.body.classList.remove('crypto-dialog-open');
        if (restoreFocus && returnFocus && document.contains(returnFocus)) {
          returnFocus.focus({ preventScroll: true });
        }
        returnFocus = null;
      }

      function closeDialog(restoreFocus) {
        if (dialog.open && typeof dialog.close === 'function') {
          dialog.close();
        } else {
          dialog.removeAttribute('open');
        }
        finishClose(restoreFocus);
      }

      trigger.addEventListener('click', function () {
        if (dialog.open) {
          return;
        }
        if (!search.dataset.ready) {
          prepareSearch();
          search.dataset.ready = '1';
        }
        search.value = '';
        returnFocus = trigger;
        trigger.setAttribute('aria-expanded', 'true');
        document.body.classList.add('crypto-dialog-open');
        if (typeof dialog.showModal === 'function') {
          dialog.showModal();
        } else {
          dialog.setAttribute('open', '');
        }
        filterLanguages();
        // Keep the list visible on touch screens until the payer taps search.
        if (!window.matchMedia('(pointer: coarse)').matches) search.focus({ preventScroll: true });
      });

      closeButtons.forEach(function (button) {
        button.addEventListener('click', function () {
          closeDialog(true);
        });
      });

      dialog.addEventListener('click', function (event) {
        if (event.target === dialog) {
          closeDialog(true);
        }
      });

      dialog.addEventListener('close', function () {
        // A queued close can arrive after the dialog has already reopened.
        if (!dialog.open) finishClose(true);
      });

      dialog.addEventListener('cancel', function (event) {
        event.preventDefault();
        closeDialog(true);
      });

      dialog.addEventListener('keydown', function (event) {
        if (event.key === 'Escape' && typeof dialog.showModal !== 'function') {
          event.preventDefault();
          closeDialog(true);
        }
      });
    });
  }

  setupLanguageDialogs();

  document.querySelectorAll('.crypto-lang-option, .crypto-header-left[href], a.crypto-ghost-btn[href], a.crypto-copy-btn[href]').forEach(function (link) {
    link.addEventListener('click', function (event) {
      navigateWithTransition(event, link, 120);
    });
  });

  function setupAssetPicker() {
    var picker = document.querySelector('[data-asset-picker]');
    if (!picker) {
      return;
    }

    var tokenButtons = Array.prototype.slice.call(picker.querySelectorAll('[data-symbol].crypto-token-option'));
    var networkRows = Array.prototype.slice.call(picker.querySelectorAll('[data-network-row]'));
    var networkPanel = picker.querySelector('[data-network-panel]');
    var emptyState = picker.querySelector('[data-network-empty]');
    var searchEmpty = picker.querySelector('[data-search-empty]');
    var tokenSearch = picker.querySelector('[data-token-search]');
    var clearTokenButton = picker.querySelector('[data-clear-token]');
    var tokenStageTitle = picker.querySelector('[data-token-stage-title]');
    var tokenStageIcon = picker.querySelector('[data-token-stage-icon]');

    // Put common payment assets first in both reading and keyboard order.
    // Keep the server list intact for every other supported asset.
    var priority = ['USDT', 'USDC', 'BTC', 'ETH', 'SOL', 'TRX', 'AVAX', 'BNB'];
    var tokenList = picker.querySelector('.crypto-token-list');
    var bySymbol = new Map(tokenButtons.map(function (button) {
      return [normalized(button.dataset.symbol), button];
    }));
    priority.reverse().forEach(function (symbol) {
      var button = bySymbol.get(symbol);
      if (button) tokenList.prepend(button);
    });
    networkRows.forEach(function (row) {
      var button = bySymbol.get(normalized(row.dataset.symbol));
      if (button) button.dataset.tokenSearchText += ' ' + row.dataset.assetName;
    });

    function updateLanguageLinks(symbol) {
      document.querySelectorAll('.crypto-lang-option').forEach(function (option) {
        var target = new URL(option.href);
        if (symbol) target.searchParams.set('asset', symbol);
        else target.searchParams.delete('asset');
        option.href = target.href;
      });
    }

    function normalized(value) {
      return String(value || '').trim().toUpperCase();
    }

    function updateTokenFilter() {
      var query = String(tokenSearch && tokenSearch.value || '').trim().toLowerCase();
      tokenButtons.forEach(function (button) {
        var haystack = String(button.getAttribute('data-token-search-text') || button.textContent || '').toLowerCase();
        button.hidden = query !== '' && haystack.indexOf(query) === -1;
      });
      if (searchEmpty) {
        searchEmpty.hidden = !query || !tokenButtons.length || tokenButtons.some(function (button) {
          return !button.hidden;
        });
      }
    }

    function selectToken(symbol, focusPanel) {
      var active = bySymbol.get(normalized(symbol));
      var selected = active ? active.dataset.symbol : '';
      var rows = 0;
      networkRows.forEach(function (row) {
        row.hidden = !selected || row.dataset.symbol !== selected;
        if (!row.hidden) rows++;
      });
      emptyState.hidden = !selected || rows > 0;
      tokenStageTitle.textContent = selected;
      tokenStageIcon.replaceChildren();
      if (active) {
        tokenStageIcon.appendChild(active.querySelector('.crypto-token-icon').cloneNode(true));
      }
      picker.classList.toggle('has-token', !!active);
      picker.dataset.selectedSymbol = selected;
      picker.scrollTop = 0;
      updateLanguageLinks(selected);
      if (focusPanel && active) {
        var firstOption = networkPanel.querySelector('[data-network-row]:not([hidden]) button:enabled');
        (firstOption || clearTokenButton).focus({preventScroll: true});
        if (picker.getBoundingClientRect().top < 0) picker.scrollIntoView({block: 'start'});
      }
    }

    tokenButtons.forEach(function (button) {
      button.addEventListener('click', function () {
        if (tokenSearch) {
          tokenSearch.value = '';
          updateTokenFilter();
        }
        selectToken(button.dataset.symbol, true);
      });
    });

    if (tokenSearch) {
      tokenSearch.addEventListener('input', updateTokenFilter);
      tokenSearch.addEventListener('keydown', function (event) {
        if (event.isComposing || event.key !== 'Enter') return;
        // Selecting a search result moves focus to a network submit button.
        // Consume this key so it cannot also submit the first network.
        event.preventDefault();
        var results = tokenList.querySelectorAll('button:not([hidden])');
        if (results.length === 1) results[0].click();
        else if (results.length > 1) results[0].focus();
      });
    }
    picker.addEventListener('keydown', function (event) {
      if (event.key === 'Enter' && event.repeat) event.preventDefault();
    }, true);
    if (clearTokenButton) {
      clearTokenButton.addEventListener('click', function () {
        selectToken('', false);
        if (tokenSearch) {
          tokenSearch.focus();
        }
      });
    }

    var querySymbol = '';
    try {
      querySymbol = new URLSearchParams(window.location.search).get('asset') || '';
    } catch (err) {}
    var initialSymbol = picker.getAttribute('data-selected-symbol') || querySymbol;
    if (!initialSymbol && tokenButtons.length === 1) {
      initialSymbol = tokenButtons[0].getAttribute('data-symbol');
    }
    selectToken(initialSymbol, false);
  }

  setupAssetPicker();

  document.querySelectorAll('.crypto-flow-select .crypto-network-option').forEach(function (button) {
    button.addEventListener('click', function (event) {
      if (button.disabled || button.dataset.pressSubmit === '1') {
        event.preventDefault();
        return;
      }
      var form = button.form;
      if (!form) {
        return;
      }
      event.preventDefault();
      button.dataset.pressSubmit = '1';
      document.body.classList.add('checkout-navigating');
      window.setTimeout(function () {
        if (form.requestSubmit) {
          form.requestSubmit(button);
          return;
        }
        form.submit();
      }, 105);
    });
  });

  tick();
});
