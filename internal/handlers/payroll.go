package handlers

import "time"

// Fixed pay is a monthly amount in minor units. Round cumulative entitlement
// at each boundary so two adjacent exports add up to the same monthly figure.
func fixedPay(p teamProfile, from, to string) int64 {
	rate := moneyCents(p.Salary)
	if rate <= 0 || (p.Inactive && p.EmployedTo == "") {
		return 0
	}
	from = max(from, p.EmployedFrom)
	if p.EmployedTo != "" {
		to = min(to, p.EmployedTo)
	}
	if from > to {
		return 0
	}
	start, _ := time.Parse(time.DateOnly, from)
	end, _ := time.Parse(time.DateOnly, to)
	total := int64(0)
	for date := start; !date.After(end); {
		next := time.Date(date.Year(), date.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		days := int64(next.AddDate(0, 0, -1).Day())
		last := days
		if end.Before(next) {
			last = int64(end.Day())
		}
		prorate := func(n int64) int64 { return (rate*n + days/2) / days }
		total += prorate(last) - prorate(int64(date.Day()-1))
		date = next
	}
	return total
}

// Allocate the receipt proportionally across its items. Supplies share the
// discount but do not earn commission. Only issued fiscal documents count,
// with returns reversing revenue in the period of the return.
const commissionQuery = `
 WITH receipts AS (
   SELECT 'p'||payment_id AS ref,amount,procedure_ids FROM vetapp_private.collections
    WHERE zip=? AND paid_on BETWEEN ?::date AND ?::date
   UNION ALL
   SELECT 'f'||id, (cash+card)*CASE WHEN refund_of IS NULL THEN 1 ELSE -1 END,procedure_ids
    FROM vetapp_private.fiscal_sales WHERE zip=? AND state='issued'
    AND (issued_at AT TIME ZONE 'Asia/Tbilisi')::date BETWEEN ?::date AND ?::date
 ), items AS (
   SELECT r.ref,r.amount,v.vetname,round(v.price::numeric*100) AS price,
    coalesce((SELECT sum(round((item->>'unitPrice')::numeric*100*replace(item->>'quantity',',','.')::numeric))
     FROM jsonb_array_elements(NULLIF(l.lines,'null'::jsonb)) item WHERE item->>'excluded'='false'),0) AS supplies
   FROM receipts r CROSS JOIN LATERAL jsonb_array_elements_text(r.procedure_ids) ids(id)
   JOIN vaccination v ON v.id=ids.id::bigint AND v.sk=?
   LEFT JOIN vetapp_private.visit_lines l ON l.procedure_id=v.id
   WHERE v.price ~ '^[0-9]{1,9}([.][0-9]{1,2})?$'
 ), allocated AS (
   SELECT vetname,amount*greatest(price-supplies,0)/nullif(sum(price) OVER (PARTITION BY ref),0) AS net FROM items
 )
 SELECT vetname AS vet,coalesce(round(sum(net)),0)::bigint AS cents FROM allocated GROUP BY vetname`

func commission(cents, pct int64) int64 {
	if cents < 0 {
		return -commission(-cents, pct)
	}
	return cents/10000*pct + (cents%10000*pct+5000)/10000
}
