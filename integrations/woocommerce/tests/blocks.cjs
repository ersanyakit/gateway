const assert = require('node:assert/strict');
let method;
global.window = {
  wc: {
    wcSettings: { getSetting(name) {
      assert.equal(name, 'gateway_crypto_data');
      return { title: 'Test', description: 'Checkout' };
    } },
    wcBlocksRegistry: { registerPaymentMethod(config) { method = config; } },
  },
  wp: { element: { createElement: (tag, props, text) => ({ tag, text }) } },
};
require('../gateway-crypto/blocks.js');
assert.equal(method.name, 'gateway_crypto');
assert.equal(method.ariaLabel, 'Test');
assert.equal(method.content.text, 'Checkout');
assert.equal(method.canMakePayment(), true);
assert.deepEqual(method.supports.features, ['products']);
console.log('Checkout Blocks registration passed.');
