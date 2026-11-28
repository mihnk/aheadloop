import { discounted, format } from './price.js';

const total = discounted(1999, 15);
console.log(`total ${format(total)}`);
if (format(total) !== '16.99') {
  console.error('unexpected total');
  process.exit(1);
}
