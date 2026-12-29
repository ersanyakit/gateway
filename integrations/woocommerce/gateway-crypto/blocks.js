(() => {
  const { title, description } = window.wc.wcSettings.getSetting('gateway_crypto_data', {});
  const el = window.wp.element.createElement;
  const label = title || 'Gateway Crypto';
  const content = el('p', null, description || '');
  window.wc.wcBlocksRegistry.registerPaymentMethod({
    name: 'gateway_crypto',
    label: el('span', null, label),
    ariaLabel: label,
    content,
    edit: content,
    canMakePayment: () => true,
    supports: { features: ['products'] },
  });
})();
