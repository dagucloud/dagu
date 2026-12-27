// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v3/internal/ir"
)

func TestSelectedSecrets(t *testing.T) {
	t.Parallel()

	const secret = `DATA={"password":"hunter2","host":"db.internal","pin":4821,"port":443,"tls":true,"name":"db",` +
		`"none":null,"users":[{"pw":"first"},{"pw":"second"}],"app":{"key":"app-key"}}`
	tests := []struct {
		name, yaml string
		env        []string
		want       []string
	}{
		{name: "Braced", yaml: `{run: "login ${DATA.password}"}`, want: []string{"hunter2"}},
		{name: "Bare", yaml: `{run: "login $DATA.password now"}`, want: []string{"hunter2"}},
		{name: "Number", yaml: `{run: "echo ${DATA.pin}"}`, want: []string{"4821"}},
		{name: "ListItems", yaml: `{run: "echo ${DATA.users[0].pw} ${DATA.users[1].pw}"}`, want: []string{"first", "second"}},
		{name: "Expression", yaml: `{run: "echo ${DATA.password | ascii_upcase}"}`, want: []string{"HUNTER2"}},
		{name: "Object", yaml: `{run: "echo ${DATA.app}"}`, want: []string{`{"key":"app-key"}`}},
		{name: "ShortAndCommon", yaml: `{run: "echo ${DATA.port} ${DATA.tls} ${DATA.name} ${DATA.none} ${DATA.missing}"}`},
		{name: "WholeSecret", yaml: `{run: "echo ${DATA}"}`},
		{name: "OtherVariable", yaml: `{run: "echo ${ITEM.password}"}`},
		{name: "VariableWithSecret", yaml: `{env: [{CONN: "${DATA}"}], run: "echo ${CONN.password}"}`, want: []string{"hunter2"}},
		{name: "QualifiedVariable", yaml: `{env: [{CONN: "${env.DATA}"}], run: "echo ${CONN.password}"}`, want: []string{"hunter2"}},
		{name: "QualifiedParam", yaml: `{env: [{CONN: "${params.LOGIN}"}], run: "echo ${CONN.password}"}`, env: []string{"LOGIN=" + secret[len("DATA="):]}, want: []string{"hunter2"}},
		{name: "EntryWithSecret", yaml: `{env: ["CONN=${DATA}"], run: "echo ${CONN.password}"}`, want: []string{"hunter2"}},
		{name: "VariableWithPart", yaml: `{env: [{APP: "${DATA.app}"}], run: "echo ${APP.key}"}`, want: []string{`{"key":"app-key"}`, "app-key"}},
		{name: "ParamWithSecret", yaml: `{run: "echo ${CONN.password}"}`, env: []string{"CONN=" + secret[len("DATA="):]}, want: []string{"hunter2"}},
		{name: "RunEnv", yaml: `{run: "true"}`, env: []string{"PW=${DATA.password}"}, want: []string{"hunter2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag := &ir.DAG{YamlData: []byte("steps:\n  - " + tt.yaml + "\n")}
			assert.ElementsMatch(t, tt.want, selectedSecrets(t.Context(), dag, tt.env, []string{"PLAIN=text", secret}))
		})
	}

	base := &ir.DAG{BaseConfigData: []byte("ssh: {password: \"${DATA.password}\"}\n")}
	assert.Equal(t, []string{"hunter2"}, selectedSecrets(t.Context(), base, nil, []string{secret}), "base config")

	// The search ends for a variable that adds to its own value.
	growing := &ir.DAG{YamlData: []byte(`env: [{LIST: "${DATA.users}"}, {LIST: "${LIST.[0:] + [1]}"}, {PW: "${LIST.[0].pw}"}]`)}
	assert.Contains(t, selectedSecrets(t.Context(), growing, nil, []string{secret}), "first", "growing variable")
}
