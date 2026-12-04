module example.com/module

go 1.27

require (
	example.com/heavy v0.0.0
	example.com/light v0.0.0
)

replace (
	example.com/heavy => ./heavy
	example.com/light => ./light
)
