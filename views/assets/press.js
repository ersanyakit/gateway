// Visual feedback only. All native activation, navigation and form events
// continue on their normal schedule, even when a tap is shorter than 95 ms.
(() => {
  'use strict';

  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  const controls = 'button, a[href], [role="button"], summary';
  const rows = 'summary, [role="menuitem"], [role="option"], .admin-nav-link, .dash-tab, .crypto-network-option, .crypto-lang-option, .auth-option';
  const passive = {capture: true, passive: true};
  let press;

  function reset() {
    if (!press) return;
    const {element, animation, timer} = press;
    clearTimeout(timer);
    animation.cancel();
    element.removeAttribute('data-gw-held');
    element.removeAttribute('data-gw-inline');
    element.removeAttribute('data-gw-wave');
    element.style.removeProperty('--gw-point');
    element.style.removeProperty('--gw-radius');
    press = null;
  }

  function wave(element, rect, event) {
    // Don't replace an existing decorative pseudo-element or change an
    // absolute, fixed or sticky control's positioning scheme.
    if (getComputedStyle(element, '::before').content !== 'none') return;
    const x = event.key ? .5 : (event.clientX - rect.left) / rect.width;
    const y = event.key ? .5 : (event.clientY - rect.top) / rect.height;
    const radius = Math.hypot(Math.max(x, 1 - x) * rect.width, Math.max(y, 1 - y) * rect.height);
    element.style.setProperty('--gw-point', (100 * x) + '% ' + (100 * y) + '%');
    element.style.setProperty('--gw-radius', radius + 'px');
    element.setAttribute('data-gw-wave', getComputedStyle(element).position);
  }

  function start(event) {
    if (reduced.matches || !(event.target instanceof Element)) return;
    const element = event.target.closest(controls);
    if (!element || !element.animate || element.closest(':disabled, [disabled], [aria-disabled="true"], [inert]')) return;
    // FAQ rows stay fixed against their dividers. The chevron signals expansion.
    if (element.matches('.home-faq-list summary, .panel-tree summary')) return;
    if (event.target.closest('input, select, textarea, [contenteditable="true"]')) return;
    if (event.key === ' ' && element.matches('a[href]:not([role="button"])')) return;

    reset();
    const rect = element.getBoundingClientRect();
    if (!rect.width || !rect.height) return;
    if (getComputedStyle(element).display === 'inline' && element.getClientRects().length === 1) {
      element.setAttribute('data-gw-inline', '');
    }
    wave(element, rect, event);
    element.setAttribute('data-gw-held', '');
    // The individual scale property composes with component transforms.
    const scale = element.matches(rows) && rect.width > 180 ? .98 : .96;
    const animation = element.animate([{scale: 1}, {scale}], {
      duration: 85, easing: 'ease-out', fill: 'forwards'
    });
    press = {element, animation, scale, pointer: event.pointerId, key: event.key, since: performance.now()};
  }

  function release() {
    if (!press || press.released) return;
    press.released = true;
    press.timer = setTimeout(() => {
      const {element, scale} = press;
      element.removeAttribute('data-gw-held');
      press.animation.cancel();
      press.animation = element.animate([{scale}, {scale: 1}], {duration: 160, easing: 'ease-out'});
      // Keep the pseudo-element until both the wave and restore have finished.
      press.timer = setTimeout(reset, Math.max(180, 350 - (performance.now() - press.since)));
    }, Math.max(0, 95 - (performance.now() - press.since)));
  }

  document.addEventListener('pointerdown', event => {
    if (event.isPrimary && event.button === 0) start(event);
  }, passive);
  document.addEventListener('pointerup', event => {
    if (press?.pointer === event.pointerId) release();
  }, passive);
  document.addEventListener('pointercancel', event => {
    if (press?.pointer === event.pointerId) reset();
  }, passive);
  document.addEventListener('keydown', event => {
    if (event.repeat || event.altKey || event.ctrlKey || event.metaKey || event.isComposing) return;
    if (event.key === ' ' || event.key === 'Enter') start(event);
  }, passive);
  document.addEventListener('keyup', event => {
    if (press?.key === event.key) release();
  }, passive);
  document.addEventListener('focusout', event => {
    if (press?.key && press.element === event.target) reset();
  }, passive);
  document.addEventListener('scroll', reset, passive);
  window.addEventListener('blur', reset);
  window.addEventListener('pagehide', reset);
  reduced.addEventListener('change', reset);
})();
