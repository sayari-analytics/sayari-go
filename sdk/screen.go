package sdk

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"sync"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

var ErrNoMatchFound = errors.New("no match found for this entity")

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

// ErrMissingHeader is returned when the CSV to screen has no header row.
var ErrMissingHeader = errors.New("csv has no header row")

// screenCSV resolves and summarizes each row received on csvDataChan. It stops
// early, reporting on errChan, on the first error other than ErrNoMatchFound,
// and abandons any pending send once ctx is cancelled.
// csvRow is a data row of the CSV together with its 1-based line number in
// the file, so failures can be located without logging the row's contents
// (screened-party names, identifiers and addresses are sensitive).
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
			// stop if we have an error more serious than being unable to resolve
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

// ScreenCSVEntities resolves every row of the CSV at csvPath to an entity and
// fetches its summary. It returns the entities with risks, those without, and
// the rows that could not be resolved. The first row must be a header whose
// columns are all resolution fields (see attributeFieldsMap). Any error other
// than an unresolvable row aborts the whole screen.
func (c *Connection) ScreenCSVEntities(ctx context.Context, csvPath string) ([]*sayari.EntitySummaryResponse, []*sayari.EntitySummaryResponse, [][]string, error) {
	var riskyEntities []*sayari.EntitySummaryResponse
	var nonRiskyEntities []*sayari.EntitySummaryResponse
	var unresolved [][]string

	// Load in CSV
	rows, err := loadCSV(csvPath)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(rows) == 0 {
		return nil, nil, nil, ErrMissingHeader
	}

	// Use the header row to map which columns contain which attribute. This
	// is done before any worker starts so the map is never written concurrently.
	attributeColMap := make(map[string][]int)
	if err := mapCSV(rows[0], attributeColMap); err != nil {
		return nil, nil, nil, err
	}

	// Cancelling on return stops the feeder and workers if we bail out early.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Results are unbuffered so that every result has been received by the
	// time the workers finish, and "done" cannot overtake a pending result.
	// concurrency reduced from 3 -> 1 to cope with rate limiting
	numWorkers := 1
	csvDataChan := make(chan csvRow)
	summaryChan := make(chan sayari.EntitySummaryResponse)
	unresolvedChan := make(chan []string)
	errChan := make(chan error)
	var wg = sync.WaitGroup{}

	// start workers
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go screenCSV(ctx, c, attributeColMap, csvDataChan, summaryChan, unresolvedChan, &wg, errChan)
	}

	// send data rows to workers
	go func() {
		defer close(csvDataChan)
		for i, row := range rows[1:] {
			select {
			// rows[0] is the header on line 1, so rows[1:][i] is on line i+2
			case csvDataChan <- csvRow{line: i + 2, fields: row}:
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
			return nil, nil, nil, err
		case <-done:
			// A worker may have stopped because the caller's ctx was cancelled.
			if err := ctx.Err(); err != nil {
				return nil, nil, nil, err
			}
			return riskyEntities, nonRiskyEntities, unresolved, nil
		}
	}
}

func loadCSV(csvPath string) ([][]string, error) {
	data, err := os.Open(csvPath)
	if err != nil {
		return nil, err
	}
	defer data.Close()

	reader := csv.NewReader(data)
	rows, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}

	return rows, nil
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

// InvalidCellError reports a CSV cell whose value is not valid for its column.
// It locates the cell by line and column only: the value itself is omitted
// because rows hold screened-party data that must not end up in logs.
type InvalidCellError struct {
	Line   int    // 1-based line in the CSV file
	Column int    // 1-based column in the CSV file
	Field  string // resolution field of the column, e.g. "country"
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

	// The generated query encoder cannot serialize the BothIdentifierTypes
	// union (it has no url-tagged fields), so Resolution.Identifier would be
	// silently dropped. Validate each identifier type here and send it as an
	// explicit "identifier" query parameter instead.
	identifiers := url.Values{}
	if colNums, ok := attributeColMap[identifier]; ok {
		for _, colNum := range colNums {
			providedIdentifier := strings.ToLower(row[colNum])
			// accept a strong identifier type, falling back to a weak one
			if _, err := sayari.NewIdentifierTypeFromString(providedIdentifier); err != nil {
				if _, err := sayari.NewWeakIdentifierTypeFromString(providedIdentifier); err != nil {
					return "", invalid(colNum, identifier)
				}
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
		return "", err
	}

	if len(entity.Data) == 0 {
		return "", ErrNoMatchFound
	}
	return entity.Data[0].EntityId, nil
}
