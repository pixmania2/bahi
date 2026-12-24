// W2, hot account: 90% of the entries credit one account from a random one.
// The other 10% are the entries of W1.
import { hotAccount, post, randomAccount } from './lib.js';
import uniform from './w1_uniform.js';

export { options, handleSummary } from './lib.js';

export default function () {
  if (Math.random() < 0.9) post(randomAccount(), hotAccount());
  else uniform();
}
