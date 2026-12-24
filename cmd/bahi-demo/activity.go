package main

import (
	"fmt"
	"math/rand/v2"
)

// Accounts the demo adds to the in-smb-trading chart. The parties are
// invented.
const (
	custA  = "1400:cust-a"
	custB  = "1400:cust-b"
	suppX  = "2100:supp-x"
	suppY  = "2100:supp-y"
	wallet = "2200:wallet-cust-a"
)

// Template accounts the demo posts to.
const (
	cash            = "1000"
	bank            = "1010"
	stock           = "1200"
	inputCGST       = "1310"
	inputSGST       = "1311"
	inputIGST       = "1312"
	outputCGST      = "2310"
	outputSGST      = "2311"
	outputIGST      = "2312"
	capital         = "3000"
	sales           = "4000"
	salesReturns    = "4010"
	discountGot     = "4200"
	costOfGoods     = "5000"
	discountAllowed = "5200"
	roundOff        = "5900"
)

const (
	debit  = "debit"
	credit = "credit"
)

// line is one entry line as the API takes it. Amounts are strings on the
// wire (ADR-0008); json's ",string" option writes the int64 as one.
type line struct {
	AccountCode string `json:"account_code"`
	Direction   string `json:"direction"`
	AmountMinor int64  `json:"amount_minor,string"`
}

// posting is one entry of the business: a bill, its cost side, a receipt.
type posting struct {
	ref   string // document number, used as external_ref and Idempotency-Key
	date  string
	what  string
	lines []line
}

// amount is the figure on the document, such as the bill total or the sum
// paid. In every posting of the demo that is the largest line.
func (p posting) amount() int64 {
	var most int64
	for _, l := range p.lines {
		most = max(most, l.AmountMinor)
	}
	return most
}

// party is a customer or supplier of the demo business.
type party struct {
	name, account string
	interState    bool  // IGST instead of CGST + SGST
	discountPct   int64 // cash discount when a bill is paid
	unpaid        []int64
}

// book writes the postings of the demo business in date order.
type book struct {
	rng      *rand.Rand
	postings []posting
	count    map[string]int // documents so far, per number series
}

// activity returns the opening balances and three months of trading,
// January to March 2026, following the posting rules in
// docs/reference/from-accounting-product.md §3. The same seed always gives
// the same postings. The months are fixed and in the past, so the output
// does not depend on the day the demo runs.
func activity(seed uint64) []posting {
	b := &book{
		// #nosec G404 -- repeatable demo data, not a secret
		rng:   rand.New(rand.NewPCG(seed, 0)),
		count: map[string]int{},
	}
	a := &party{name: "Customer A", account: custA}
	c := &party{name: "Customer B", account: custB, interState: true, discountPct: 2}
	x := &party{name: "Supplier X", account: suppX}
	y := &party{name: "Supplier Y", account: suppY, interState: true, discountPct: 1}

	b.add(b.number("OPN"), "2026-01-01", "Opening balances",
		line{stock, debit, 500_000_00}, line{cash, debit, 50_000_00}, line{bank, debit, 300_000_00},
		line{capital, credit, 850_000_00})
	for month := 1; month <= 3; month++ {
		on := func(day int) string { return fmt.Sprintf("2026-%02d-%02d", month, day) }
		b.purchase(on(3), x)
		b.sale(on(5), a)
		b.sale(on(10), c)
		b.purchase(on(12), y)
		b.sale(on(17), a)
		if month == 2 {
			b.salesReturn(on(18), a)
		}
		b.receipt(on(20), a)
		b.sale(on(24), c)
		b.receipt(on(26), c)
		if month%2 == 1 {
			b.payment(on(28), x)
		} else {
			b.payment(on(28), y)
		}
	}
	return b.postings
}

func (b *book) number(series string) string {
	b.count[series]++
	return fmt.Sprintf("%s-%03d", series, b.count[series])
}

// add appends a posting, leaving out lines with amount 0 (no round-off, no
// discount): the ledger only takes positive amounts.
func (b *book) add(ref, date, what string, lines ...line) {
	p := posting{ref: ref, date: date, what: what}
	for _, l := range lines {
		if l.AmountMinor != 0 {
			p.lines = append(p.lines, l)
		}
	}
	b.postings = append(b.postings, p)
}

// amount picks a value from lo up to, not including, hi, in paise.
func (b *book) amount(lo, hi int64) int64 { return lo + b.rng.Int64N(hi-lo) }

// purchase: stock and input tax against the supplier.
func (b *book) purchase(date string, from *party) {
	value := b.amount(40_000_00, 90_000_00)
	cgst, sgst, igst := gst(value, from.interState)
	total, diff := roundToRupee(value + cgst + sgst + igst)
	b.add(b.number("PUR"), date, "Purchase from "+from.name,
		line{stock, debit, value},
		line{inputCGST, debit, cgst}, line{inputSGST, debit, sgst}, line{inputIGST, debit, igst},
		line{roundOff, debit, max(diff, 0)},
		line{from.account, credit, total}, line{roundOff, credit, max(-diff, 0)})
	from.unpaid = append(from.unpaid, total)
}

// sale: the bill, then its cost side as a second entry.
func (b *book) sale(date string, to *party) {
	value := b.amount(20_000_00, 50_000_00)
	cgst, sgst, igst := gst(value, to.interState)
	total, diff := roundToRupee(value + cgst + sgst + igst)
	ref := b.number("SAL")
	b.add(ref, date, "Sale to "+to.name,
		line{to.account, debit, total}, line{roundOff, debit, max(-diff, 0)},
		line{sales, credit, value},
		line{outputCGST, credit, cgst}, line{outputSGST, credit, sgst}, line{outputIGST, credit, igst},
		line{roundOff, credit, max(diff, 0)})
	cost := value * 70 / 100
	b.add(ref+"-COST", date, "Cost of "+ref, line{costOfGoods, debit, cost}, line{stock, credit, cost})
	to.unpaid = append(to.unpaid, total)
}

// salesReturn: a credit note for goods worth 1,000 rupees before tax, and
// the goods coming back into stock at cost.
func (b *book) salesReturn(date string, from *party) {
	const value = 1_000_00
	cgst, sgst, igst := gst(value, from.interState)
	ref := b.number("CRN")
	b.add(ref, date, "Return from "+from.name,
		line{salesReturns, debit, value},
		line{outputCGST, debit, cgst}, line{outputSGST, debit, sgst}, line{outputIGST, debit, igst},
		line{from.account, credit, value + cgst + sgst + igst})
	const cost = value * 70 / 100
	b.add(ref+"-COST", date, "Stock back from "+ref, line{stock, debit, cost}, line{costOfGoods, credit, cost})
}

// receipt: a customer pays the oldest unpaid bill, less any discount.
func (b *book) receipt(date string, from *party) {
	bill, discount := from.settleOldest()
	b.add(b.number("RCT"), date, "Receipt from "+from.name,
		line{bank, debit, bill - discount}, line{discountAllowed, debit, discount},
		line{from.account, credit, bill})
}

// payment: the business pays its oldest unpaid bill, less any discount.
func (b *book) payment(date string, to *party) {
	bill, discount := to.settleOldest()
	b.add(b.number("PAY"), date, "Payment to "+to.name,
		line{to.account, debit, bill},
		line{bank, credit, bill - discount}, line{discountGot, credit, discount})
}

func (p *party) settleOldest() (bill, discount int64) {
	bill, p.unpaid = p.unpaid[0], p.unpaid[1:]
	return bill, bill * p.discountPct / 100
}

// gst returns 18% tax on value: IGST between states, otherwise CGST and
// SGST, where SGST takes the odd paisa.
func gst(value int64, interState bool) (cgst, sgst, igst int64) {
	tax := (value*18 + 50) / 100
	if interState {
		return 0, 0, tax
	}
	return tax / 2, tax - tax/2, 0
}

// roundToRupee rounds a positive amount in paise to whole rupees, 50 paise
// upwards, and returns the rounded amount and what rounding added.
func roundToRupee(amount int64) (rounded, diff int64) {
	rounded = (amount + 50) / 100 * 100
	return rounded, rounded - amount
}
