package MandiPrice_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/model"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/MandiPrice"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/internal/common/util"
	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/jsonmapper"
)

const nearbyMapping = "mandi-price-nearby.select.yaml"

const nearbyPath = "/v1/fetch-agmarknet-vistaar-location"

// nearbySelect is a farmer at Matheran asking for tomato; coverageAreas holds
// the farmer's point, and the resource is only the nearest mandi discover found.
const nearbySelect = `{
  "context": {
    "version": "2.0.0",
    "action": "select", "receiverId": "oan.test",
    "networkId": "oan-dev",
    "transactionId": "3b1e7c90-2f4d-4a8e-9b61-0d5c8e7a1f23",
    "messageId": "5c2a9e41-7b3d-4f60-8e12-6a9d0b4c3e71",
    "timestamp": "2026-12-01T06:12:01.330Z"
  },
  "message": {
    "contract": {
      "commitments": [
        {
          "status": { "descriptor": { "code": "ACTIVE", "name": "active" } },
          "resources": [
            {
              "id": "resource:mandi-price:market:1631",
              "quantity": { "count": 1 },
              "resourceAttributes": {
                "@context": "https://openagrinet.github.io/network-specs/schema/MandiPrice/v0.1/context.jsonld",
                "@type": "openagrinet:MandiPrice",
                "informationMode": "OnDemand",
                "subjectCategories": ["Market"],
                "supportedCommodities": [{ "code": "65", "name": "Tomato" }],
                "supportedPriceFields": ["Minimum", "Maximum", "Modal"],
                "coverageAreas": [{ "type": "Point", "coordinates": [73.27, 18.99] }],
                "market": { "marketName": "APMC Panvel" },
                "validity": { "startsAt": "2026-11-30T00:00:00+05:30", "endsAt": "2026-11-30T23:59:59+05:30" }
              }
            }
          ],
          "offer": {
            "id": "offer:mandi-price:open-data",
            "resourceIds": ["resource:mandi-price:market:1631"],
            "provider": { "id": "agmarknet", "descriptor": { "name": "Agmarknet Vistaar" } }
          }
        }
      ]
    }
  }
}`

// nearbyRows has the documented row shape; the values are made up. Two
// varieties of one crop, one mandi, one day.
const nearbyRows = `[
  {
    "State": "Maharashtra", "District": "Raigad", "Market": "APMC Panvel",
    "Commodity": "Tomato", "Variety": "Local", "Grade": "FAQ", "Group": "Vegetables",
    "Min Price": "1000", "Max Price": "1600", "Modal Price": "1300",
    "Price Unit": "Rs./Qtl", "Arrival Date": "30-11-2026"
  },
  {
    "State": "Maharashtra", "District": "Raigad", "Market": "APMC Panvel",
    "Commodity": "Tomato", "Variety": "Hybrid", "Grade": "FAQ", "Group": "Vegetables",
    "Min Price": "1200", "Max Price": "1800", "Modal Price": "1500",
    "Price Unit": "Rs./Qtl", "Arrival Date": "30-11-2026"
  }
]`

type nearbyRun struct {
	query  url.Values
	called bool
	answer map[string]any
	err    error
}

func runNearby(t *testing.T, request, providerBody string) nearbyRun {
	t.Helper()
	return runNearbyAnswering(t, request, http.StatusOK, providerBody, nil)
}

func runNearbyAnswering(t *testing.T, request string, status int, providerBody string, answerStatuses []int) nearbyRun {
	t.Helper()

	mappings := serveMappings(t)
	defer mappings.Close()

	var run nearbyRun
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run.called = true
		run.query = r.URL.Query()
		w.WriteHeader(status)
		fmt.Fprint(w, providerBody)
	}))
	defer upstream.Close()

	mapper, closeMapper, err := jsonmapper.New(context.Background(), &jsonmapper.Config{})
	if err != nil {
		t.Fatalf("failed to build the mapper: %v", err)
	}
	defer closeMapper()

	registry := &stubRegistry{plan: &model.ProviderRecord{
		BindingKey:     shippedBindingKey,
		ParticipantID:  "agmarknet",
		CapabilityCode: shippedCapability,
		BaseURL:        upstream.URL,
		Actions: map[string]model.ActionPlan{
			"select": {Method: http.MethodGet, Path: nearbyPath,
				Mappings: mappings.URL + "/" + nearbyMapping, TimeoutMs: 30000},
		},
	}}
	step, closeStep, err := MandiPrice.New(context.Background(), nil, registry, mapper,
		&MandiPrice.Config{
			BindingKeys: []string{shippedBindingKey},
			AuthByProvider: map[string]*common.AuthProfile{
				strings.Split(shippedBindingKey, "|")[0]: {Scheme: util.AuthSchemeNone, AnswerStatuses: answerStatuses},
			},
		})
	if err != nil {
		t.Fatalf("failed to build the step: %v", err)
	}
	defer closeStep()

	stepCtx := &model.StepContext{Context: t.Context(), OwnSubscriberID: "oan.test", Body: []byte(request)}
	if run.err = step.Run(stepCtx); run.err != nil {
		return run
	}
	if err := json.Unmarshal(stepCtx.ResponseBody, &run.answer); err != nil {
		t.Fatalf("the answer is not JSON: %v\n%s", err, stepCtx.ResponseBody)
	}
	return run
}

func nearbyRequestWith(t *testing.T, change func(attributes map[string]any)) string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(nearbySelect), &payload); err != nil {
		t.Fatalf("the fixture is not JSON: %v", err)
	}
	attributes := payload["message"].(map[string]any)["contract"].(map[string]any)["commitments"].([]any)[0].(map[string]any)["resources"].([]any)[0].(map[string]any)["resourceAttributes"].(map[string]any)
	change(attributes)
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("could not rebuild the payload: %v", err)
	}
	return string(body)
}

func TestNearbyMappingSendsTheFarmersPointForOneDay(t *testing.T) {
	run := runNearby(t, nearbySelect, nearbyRows)
	if run.err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", run.err)
	}
	for param, want := range map[string]string{
		"commodity_id": "65",
		"lat":          "18.99",
		"long":         "73.27",
		"date":         "30-11-2026",
	} {
		if got := run.query.Get(param); got != want {
			t.Errorf("upstream query %s = %q, want %q", param, got, want)
		}
	}
	for _, absent := range []string{"from_date", "to_date", "statecode", "districtcode", "marketcode", "commoditycode", "token"} {
		if run.query.Has(absent) {
			t.Errorf("upstream query carries %q, which the nearby call must not send", absent)
		}
	}
}

func TestNearbyMappingSendsARangeAsFromAndTo(t *testing.T) {
	request := nearbyRequestWith(t, func(a map[string]any) {
		a["validity"] = map[string]any{"startsAt": "2026-11-28T00:00:00+05:30", "endsAt": "2026-11-30T23:59:59+05:30"}
	})
	run := runNearby(t, request, nearbyRows)
	if run.err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", run.err)
	}
	if run.query.Get("from_date") != "28-11-2026" || run.query.Get("to_date") != "30-11-2026" {
		t.Errorf("from_date/to_date = %q/%q, want 28-11-2026/30-11-2026", run.query.Get("from_date"), run.query.Get("to_date"))
	}
	if run.query.Has("date") {
		t.Error("a range must not also send date")
	}
}

func TestNearbyMappingRefusesWhatItCannotServe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		expect string
	}{
		{"no point", func(a map[string]any) { delete(a, "coverageAreas") }, "farmer's point"},
		{"an area instead of a point", func(a map[string]any) {
			a["coverageAreas"] = []any{map[string]any{"codeScheme": "ISO-3166-2", "areaCode": "IN-MH"}}
		}, "farmer's point"},
		{"no commodity code", func(a map[string]any) {
			a["supportedCommodities"] = []any{map[string]any{"name": "Tomato"}}
		}, "commodity code"},
		{"no validity window", func(a map[string]any) { delete(a, "validity") }, "validity window"},
		{"start after end", func(a map[string]any) {
			a["validity"] = map[string]any{"startsAt": "2026-11-30T00:00:00+05:30", "endsAt": "2026-11-28T23:59:59+05:30"}
		}, "must not be after"},
		{"more than 30 days", func(a map[string]any) {
			a["validity"] = map[string]any{"startsAt": "2026-10-01T00:00:00+05:30", "endsAt": "2026-11-30T23:59:59+05:30"}
		}, "30 days"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runNearby(t, nearbyRequestWith(t, tc.change), nearbyRows)
			if run.err == nil {
				t.Fatal("expected the payload to be refused")
			}
			if !strings.Contains(run.err.Error(), tc.expect) {
				t.Errorf("error %q should carry the mapping's message about %q", run.err, tc.expect)
			}
			if run.called {
				t.Error("the provider was called for a payload the mapping refuses")
			}
		})
	}
}

func TestNearbyMappingNamesThePlaceFromTheRowAndKeepsEveryVariety(t *testing.T) {
	run := runNearby(t, nearbySelect, nearbyRows)
	if run.err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", run.err)
	}
	resources := resourcesOf(t, run.answer)
	if len(resources) != 2 {
		t.Fatalf("got %d resources, want 2 -- one per variety", len(resources))
	}

	ids := map[string]bool{}
	varieties := map[string]bool{}
	for _, resource := range resources {
		ids[resource["id"].(string)] = true
		attributes := resource["resourceAttributes"].(map[string]any)
		varieties[fmt.Sprint(attributes["variety"])] = true

		market, _ := attributes["market"].(map[string]any)
		want := map[string]any{"marketName": "APMC Panvel", "district": "Raigad", "state": "Maharashtra"}
		for key, value := range want {
			if market[key] != value {
				t.Errorf("market.%s = %v, want %v", key, market[key], value)
			}
		}
		if _, present := market["marketCode"]; present {
			t.Errorf("market carries marketCode %v; the nearby call names no market", market["marketCode"])
		}
		if attributes["informationMode"] != "Direct" || attributes["arrivalDate"] != "2026-11-30" {
			t.Errorf("informationMode/arrivalDate = %v/%v, want Direct/2026-11-30", attributes["informationMode"], attributes["arrivalDate"])
		}
		commodities, _ := attributes["supportedCommodities"].([]any)
		if len(commodities) != 1 || commodities[0].(map[string]any)["code"] != "65" {
			t.Errorf("supportedCommodities = %v, want the requested code 65 once", commodities)
		}
	}
	if len(ids) != 2 {
		t.Errorf("resource ids %v are not distinct", ids)
	}
	if !varieties["Local"] || !varieties["Hybrid"] {
		t.Errorf("varieties = %v, want Local and Hybrid", varieties)
	}

	offer, _ := firstCommitment(t, run.answer)["offer"].(map[string]any)
	referenced, _ := offer["resourceIds"].([]any)
	if len(referenced) != 2 {
		t.Fatalf("offer references %d resources, want 2", len(referenced))
	}
	for _, reference := range referenced {
		if !ids[reference.(string)] {
			t.Errorf("offer references %v, which is not among the resources returned", reference)
		}
	}
}

// agmarknetNoData and agmarknetNoToken are Agmarknet's own answers, captured on
// 2026-12-01: both come back as HTTP 400.
const (
	agmarknetNoData  = `{"success":false,"message":"No data available."}`
	agmarknetNoToken = `{"error":"Token is required"}`
)

func TestNearbyMappingAnswersNoDataWithNoResources(t *testing.T) {
	run := runNearbyAnswering(t, nearbySelect, http.StatusBadRequest, agmarknetNoData, []int{http.StatusBadRequest})
	if run.err != nil {
		t.Fatalf("Run() returned an unexpected error: %v", run.err)
	}
	if resources := resourcesOf(t, run.answer); len(resources) != 0 {
		t.Errorf("got %d resources for a no-data answer, want none", len(resources))
	}
}

func TestNearbyMappingFailsOnAnUpstreamError(t *testing.T) {
	run := runNearbyAnswering(t, nearbySelect, http.StatusBadRequest, agmarknetNoToken, []int{http.StatusBadRequest})
	if run.err == nil {
		t.Fatal("an Agmarknet error was answered as if it were no data")
	}
	if !strings.Contains(run.err.Error(), "Token is required") {
		t.Errorf("error %q should carry Agmarknet's own message", run.err)
	}
}
