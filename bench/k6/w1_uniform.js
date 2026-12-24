// W1, uniform: every entry moves money between two random accounts.
import { post, randomAccount } from './lib.js';

export { options, handleSummary } from './lib.js';

export default function () {
  const debit = randomAccount();
  let credit = randomAccount();
  while (credit === debit) credit = randomAccount();
  post(debit, credit);
}
