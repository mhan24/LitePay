package worker

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"litepay/internal/binance"
	"litepay/internal/config"
	"litepay/internal/exchange"
	"litepay/internal/model"
)

// Called under the same provider lock as the regular scan; each step is bounded and durable.
func (p *Poller) scanHistorical(parent context.Context, cfg *config.Config, provider string) error {
	return p.scanHistoryQueue(parent, cfg, provider, false)
}

func (p *Poller) scanHistoryQueue(parent context.Context, cfg *config.Config, provider string, canceledOnly bool) (result error) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	receiver := cfg.ProviderUID(provider)
	if receiver == "" {
		return nil
	}
	nextJob, saveJob := p.st.NextHistoricalScan, p.st.SaveHistoricalScan
	if canceledOnly {
		nextJob, saveJob = p.st.NextCancellationScan, p.st.SaveCancellationScan
	} else if err := p.st.QueueSettlementScan(ctx, provider, receiver, time.Duration(cfg.ProviderLookback(provider))*time.Minute); err != nil {
		return err
	}
	job, err := nextJob(ctx, provider)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if receiver != job.Receiver {
		save, done := saveContext(parent)
		defer done()
		return p.st.HistoricalScanFailure(save, job, true)
	}
	// A failed save must yield its turn just like a failed fetch. Record
	// the failure against the last durable checkpoint only.
	defer func() {
		if result == nil || parent.Err() != nil {
			return
		}
		save, done := saveContext(parent)
		defer done()
		if err := p.st.HistoricalScanFailure(save, job, false); err != nil {
			result = errors.Join(result, err)
		}
	}()
	resumed, err := p.st.ReuseHistoricalCoverage(ctx, job)
	if err != nil || resumed.State == "completed" {
		return err
	}
	job = resumed
	after := job
	if after.ChunkTo.IsZero() {
		step := time.Duration(job.ChunkMillis) * time.Millisecond
		if step <= 0 {
			step = time.Hour
		}
		after.ChunkTo = job.Cursor.Add(step)
		if after.ChunkTo.After(job.To) {
			after.ChunkTo = job.To
		}
	}
	after.ChunkTo, err = p.st.UncoveredChunkEnd(ctx, job, after.ChunkTo)
	if err != nil {
		return err
	}
	rows, err := p.fetchHistoricalChunk(ctx, cfg, provider, job.Cursor, after.ChunkTo)
	if err != nil {
		if parentErr := parent.Err(); parentErr != nil {
			return parentErr
		}
		if scanOverflow(err) {
			save, done := saveContext(parent)
			defer done()
			return p.st.ShrinkHistoricalChunk(save, job, after.ChunkTo)
		}
		return err
	}
	// A manual Bybit window may start partway through a second. If the
	// source filters on reported seconds, the first record is indexed at
	// the start of that second. Probe just that millisecond once, leaving
	// dense-page splitting and the durable cursor on their original grid.
	boundary := job.From.Truncate(time.Second)
	if provider == config.ProviderBybit && job.Cursor.Equal(job.From) && boundary.UnixMilli() < job.From.UnixMilli() {
		first, err := p.fetchHistoricalChunk(ctx, cfg, provider, boundary, boundary)
		if err != nil {
			return err
		}
		coarse := first[:0]
		for _, row := range first {
			if row.SecondPrecision && row.Overlaps(job.From, job.To) {
				coarse = append(coarse, row)
			}
		}
		if len(coarse) > 0 {
			rows, err = mergeHistory(coarse, rows)
			if err != nil {
				return err
			}
		}
	}
	after.Cursor = after.ChunkTo
	after.ChunkTo = time.Time{}
	// A short burst must not pin the rest of a long job to millisecond steps.
	if job.ChunkMillis > 0 && job.ChunkMillis < time.Hour.Milliseconds() {
		after.ChunkMillis = min(job.ChunkMillis*2, time.Hour.Milliseconds())
	}
	after.Pages++
	save, done := saveContext(parent)
	defer done()
	sameAccount := make([]model.Transaction, 0, len(rows))
	for _, row := range rows {
		if row.Provider != job.Provider || row.Receiver != job.Receiver {
			continue
		}
		sameAccount = append(sameAccount, row)
	}
	markAmbiguous(sameAccount)
	filtered := sameAccount[:0]
	for _, row := range sameAccount {
		if !row.Overlaps(job.From, job.To) {
			continue
		}
		filtered = append(filtered, row)
	}
	if !after.Cursor.Before(job.To) {
		after.State = "completed"
	}
	return saveJob(save, job, after, filtered)
}

func (p *Poller) fetchHistoricalChunk(ctx context.Context, cfg *config.Config, provider string, from, to time.Time) (rows []model.Transaction, err error) {
	defer recoverScanPanic(provider, &err)
	cli, err := p.client(ctx, cfg, provider)
	if err != nil {
		return nil, err
	}
	if provider == config.ProviderBinance {
		ctx = binance.WithRequestBudget(ctx, 4)
	}
	if to.UnixMilli()-from.UnixMilli() != 1 {
		return cli.History(ctx, from, to)
	}
	// Exchange bounds are inclusive. A one-millisecond span still contains two
	// buckets, each of which can fit even when the combined response cannot.
	second := to.Truncate(time.Millisecond)
	left, err := cli.History(ctx, from, second.Add(-time.Nanosecond))
	if err != nil {
		return nil, err
	}
	right, err := cli.History(ctx, second, to)
	if err != nil {
		return nil, err
	}
	return mergeHistory(left, right)
}

func mergeHistory(left, right []model.Transaction) (rows []model.Transaction, err error) {
	rows = make([]model.Transaction, 0, len(left)+len(right))
	seen := make(map[string]int)
	for _, page := range [][]model.Transaction{left, right} {
		for _, row := range page {
			rows, err = exchange.AppendHistory(rows, seen, row)
			if err != nil {
				return nil, err
			}
		}
	}
	return rows, nil
}
