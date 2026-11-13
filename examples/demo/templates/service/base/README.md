# {{ .values.NAME }}

A {{ .values.LANGUAGE }} service, deployed to {{ .values.ENV }} with {{ .values.REPLICAS }} replicas{{ if .values.PUBLIC }} and a public endpoint{{ end }}.

`catalog-info.yaml` lists it in the kigumi catalog: edit it to change its owner, description or relations.
