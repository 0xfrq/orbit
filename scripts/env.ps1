# Local toolchain bootstrap. All tools live on D: so C: stays untouched.
$env:GOROOT = 'D:\tools\go\go'
$env:GOPATH = 'D:\go'
$env:GOMODCACHE = 'D:\go\pkg\mod'
$env:GOCACHE = 'D:\go\cache'
$env:GOTOOLCHAIN = 'local'
$env:Path = "D:\tools\go\go\bin;D:\go\bin;D:\tools\make\bin;D:\tools\protoc\bin;$env:Path"
