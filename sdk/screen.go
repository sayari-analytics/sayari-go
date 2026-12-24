package sdk

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

var ErrNoMatchFound = errors.New("no match found for this entity")

var ErrEmptyResponse = errors.New("API returned an empty response body")

const (
	name        = "name"
	identifier  = "identifier" //TODO: support column headers that match identifier types, TBD
	country     = "country"
	address     = "address"
	dateOfBirth = "dateofbirth"
	contact     = "contact"
	entityType  = "type"
)

// TODO: add better explanations for these columns
var attributeFieldsMap = map[string]string{
	name:        "The name of the entity",
	identifier:  "...",
	country:     "Must be from the enum set",
	address:     "...",
	dateOfBirth: "...",
	contact:     "...",
	entityType:  "Must be from the enum set",
}

var ErrMissingHeader = errors.New("csv has no header row")

type csvRow struct {
	line   int
	fields []string
}

func screenCSV(ctx context.Context, c *Connection, attributeColMap map[string][]int, csvDataChan <-chan csvRow,
	summaryChan chan<- sayari.EntitySummaryResponse, unresolvedChan chan<- []string, wg *sync.WaitGroup, errChan chan<- error) {
	defer wg.Done()
	for data := range csvDataChan {
		row := data.fields
		// Attempt to resolve each entity
		entityID, err := resolveEntity(ctx, c, attributeColMap, data)
		if err != nil {
			// return if we have an error more serious than being unable to resolve
			if !errors.Is(err, ErrNoMatchFound) {
				sendErr(ctx, errChan, err)
				return
			}
			// track unresolved rows
			select {
			case unresolvedChan <- row:
			case <-ctx.Done():
				return
			}
			continue
		}
		// Get risks
		entitySummary, err := c.Entity.EntitySummary(ctx, entityID)
		if err != nil {
			log.Printf("Error fetching entity summary for CSV line %d, entity ID '%v'", data.line, entityID)
			sendErr(ctx, errChan, err)
			return
		}
		if entitySummary == nil {
			sendErr(ctx, errChan, fmt.Errorf("entity summary for CSV line %d, entity ID '%v': %w", data.line, entityID, ErrEmptyResponse))
			return
		}
		select {
		case summaryChan <- *entitySummary:
		case <-ctx.Done():
			return
		}
	}
}

func sendErr(ctx context.Context, errChan chan<- error, err error) {
	select {
	case errChan <- err:
	case <-ctx.Done():
	}
}

func (c *Connection) ScreenCSVEntities(ctx context.Context, csvPath string) ([]*sayari.EntitySummaryResponse, []*sayari.EntitySummaryResponse, [][]string, error) {
	var riskyEntities []*sayari.EntitySummaryResponse
	var nonRiskyEntities []*sayari.EntitySummaryResponse
	var unresolved [][]string

	// Load in CSV
	header, rows, err := loadCSV(ctx, csvPath)
	if err != nil {
		return nil, nil, nil, err
	}

	attributeColMap := make(map[string][]int)
	if err := mapCSV(header, attributeColMap); err != nil {
		return nil, nil, nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// concurrency reduced from 3 -> 1 to cope with rate limiting
	numWorkers := 1
	csvDataChan := make(chan csvRow)
	// Unbuffered results are all received before the workers finish, so done cannot overtake a pending result.
	summaryChan := make(chan sayari.EntitySummaryResponse)
	unresolvedChan := make(chan []string)
	errChan := make(chan error)
	var wg = sync.WaitGroup{}

	// start workers
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go screenCSV(ctx, c, attributeColMap, csvDataChan, summaryChan, unresolvedChan, &wg, errChan)
	}

	// send data to workers
	go func() {
		defer close(csvDataChan)
		for _, row := range rows {
			select {
			case csvDataChan <- row:
			case <-ctx.Done():
				return
			}
		}
	}()

	// signal when all the workers are done
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	// read results off the channels and return when done
	for {
		select {
		case summary := <-summaryChan:
			if len(summary.Risk) > 0 {
				riskyEntities = append(riskyEntities, &summary)
			} else {
				nonRiskyEntities = append(nonRiskyEntities, &summary)
			}
		case unresolvedRow := <-unresolvedChan:
			unresolved = append(unresolved, unresolvedRow)
		case err := <-errChan:
			// a cancellation can surface as the worker's earlier API error or as the context error, depending on timing
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, nil, nil, ctxErr
			}
			return nil, nil, nil, err
		case <-done:
			if err := ctx.Err(); err != nil {
				return nil, nil, nil, err
			}
			return riskyEntities, nonRiskyEntities, unresolved, nil
		}
	}
}

func loadCSV(ctx context.Context, csvPath string) ([]string, []csvRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	data, err := os.Open(csvPath)
	if err != nil {
		return nil, nil, err
	}
	defer data.Close()

	reader := csv.NewReader(data)
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil, nil, ErrMissingHeader
	}
	if err != nil {
		return nil, nil, err
	}

	var rows []csvRow
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		fields, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return header, rows, nil
		}
		if err != nil {
			return nil, nil, err
		}
		line, _ := reader.FieldPos(0)
		rows = append(rows, csvRow{line: line, fields: fields})
	}
}

// determine which fields are in which columns
func mapCSV(row []string, attributeColMap map[string][]int) error {
	for colNum, colName := range row {
		// Remove all spaces from the column name and convert to lowercase
		colName = strings.ToLower(strings.ReplaceAll(colName, " ", ""))
		// If the column is valid, note its position(s)
		if _, ok := attributeFieldsMap[colName]; !ok {
			return fmt.Errorf("column '%v' does not match to resolution field", colName)
		}
		if existingColNums, ok := attributeColMap[colName]; ok {
			attributeColMap[colName] = append(existingColNums, colNum)
		} else {
			attributeColMap[colName] = []int{colNum}
		}
	}
	return nil
}

type InvalidCellError struct {
	Line   int
	Column int
	Field  string
}

func isStrongOrWeakIdentifierType(value string) bool {
	if _, err := sayari.NewIdentifierTypeFromString(value); err == nil {
		return true
	}
	_, err := sayari.NewWeakIdentifierTypeFromString(value)
	return err == nil
}

func (e *InvalidCellError) Error() string {
	return fmt.Sprintf("CSV line %d, column %d (%s): value is not a valid %s", e.Line, e.Column, e.Field, e.Field)
}

func resolveEntity(ctx context.Context, c *Connection, attributeColMap map[string][]int, data csvRow) (string, error) {
	row := data.fields
	var entityInfo sayari.Resolution
	invalid := func(colNum int, field string) error {
		return &InvalidCellError{Line: data.line, Column: colNum + 1, Field: field}
	}

	if colNums, ok := attributeColMap[name]; ok {
		for _, colNum := range colNums {
			entityInfo.Name = append(entityInfo.Name, &row[colNum])
		}
	}

	// The generated encoder silently drops the BothIdentifierTypes union, so identifiers are sent as an explicit query parameter.
	identifiers := url.Values{}
	if colNums, ok := attributeColMap[identifier]; ok {
		for _, colNum := range colNums {
			providedIdentifier := strings.ToLower(row[colNum])
			if !isStrongOrWeakIdentifierType(providedIdentifier) {
				return "", invalid(colNum, identifier)
			}
			identifiers.Add(identifier, providedIdentifier)
		}
	}

	if colNums, ok := attributeColMap[country]; ok {
		for _, colNum := range colNums {
			parsedCountry, err := sayari.NewCountryFromString(row[colNum])
			if err != nil {
				return "", invalid(colNum, country)
			}
			entityInfo.Country = append(entityInfo.Country, &parsedCountry)
		}
	}

	if colNums, ok := attributeColMap[address]; ok {
		for _, colNum := range colNums {
			entityInfo.Address = append(entityInfo.Address, &row[colNum])
		}
	}

	if colNums, ok := attributeColMap[dateOfBirth]; ok {
		for _, colNum := range colNums {
			entityInfo.DateOfBirth = append(entityInfo.DateOfBirth, &row[colNum])
		}
	}

	if colNums, ok := attributeColMap[contact]; ok {
		for _, colNum := range colNums {
			entityInfo.Contact = append(entityInfo.Contact, &row[colNum])
		}
	}

	if colNums, ok := attributeColMap[entityType]; ok {
		for _, colNum := range colNums {
			parsedType, err := sayari.NewEntitiesFromString(row[colNum])
			if err != nil {
				return "", invalid(colNum, entityType)
			}
			entityInfo.Type = append(entityInfo.Type, &parsedType)
		}
	}

	var opts []option.RequestOption
	if len(identifiers) > 0 {
		opts = append(opts, option.WithQueryParameters(identifiers))
	}
	entity, err := c.Resolution.Resolution(ctx, &entityInfo, opts...)
	if err != nil {
		return "", sanitizeResolutionError(err, row)
	}
	if entity == nil {
		return "", fmt.Errorf("resolution for CSV line %d: %w", data.line, ErrEmptyResponse)
	}
	if len(entity.Data) == 0 {
		return "", ErrNoMatchFound
	}
	if entity.Data[0] == nil {
		return "", fmt.Errorf("resolution match for CSV line %d: %w", data.line, ErrEmptyResponse)
	}
	return entity.Data[0].EntityId, nil
}

func withoutQuery(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	redacted := "<unparseable URL>"
	if parsed, parseErr := url.Parse(urlErr.URL); parseErr == nil {
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		redacted = parsed.String()
	}
	return &url.Error{Op: urlErr.Op, URL: redacted, Err: redactedCause{cause: urlErr.Err}}
}

// redactedCause keeps the original error reachable through Unwrap, so errors.Is and errors.As still match, but only
// prints the cause when it is known not to quote request or response data. net/http formats an unparseable redirect
// Location header, which can carry the screened query, into a plain string error; failing closed on anything that is
// not a context or network error keeps that text out of returned errors and logs.
type redactedCause struct {
	cause error
}

func (e redactedCause) Error() string {
	var netErr net.Error
	if errors.Is(e.cause, context.Canceled) || errors.Is(e.cause, context.DeadlineExceeded) || errors.As(e.cause, &netErr) {
		return e.cause.Error()
	}
	return "request failed (details withheld: they may contain screened-party data)"
}

func (e redactedCause) Unwrap() error { return e.cause }
