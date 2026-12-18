package model

import "time"

type EndpointMigrationInput struct {
	Scope      string   `json:"scope"`
	APIBaseURL string   `json:"api_base_url"`
	MQTTHost   string   `json:"mqtt_host"`
	MQTTPort   int      `json:"mqtt_port"`
	Targets    []string `json:"targets"`
	PublishApp bool     `json:"publish_app"`
	AppPercent int      `json:"app_percent"`
}

type EndpointMigration struct {
	Revision   int32                     `json:"revision"`
	Scope      string                    `json:"scope"`
	APIBaseURL string                    `json:"api_base_url,omitempty"`
	MQTTHost   string                    `json:"mqtt_host,omitempty"`
	MQTTPort   int                       `json:"mqtt_port,omitempty"`
	AppPercent int                       `json:"app_percent,omitempty"`
	CreatedBy  int64                     `json:"created_by"`
	CreatedAt  time.Time                 `json:"created_at"`
	PausedAt   *time.Time                `json:"paused_at,omitempty"`
	Targets    []EndpointMigrationTarget `json:"targets"`
}

type EndpointMigrationTarget struct {
	SN        string    `json:"sn"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}

type EndpointMigrationEnvelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}
