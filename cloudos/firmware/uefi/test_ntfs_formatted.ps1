param(
    [Parameter(Mandatory = $true)]
    [string]$Tools,
    [switch]$Large
)

$ErrorActionPreference = 'Stop'
foreach ($part in @('streams', 'core', 'ntfs')) {
    $package = Join-Path $Tools "discutils.$part.0.16.13/lib/net5.0"
    $library = Get-ChildItem -LiteralPath $package -File -Filter '*.dll'
    Add-Type -Path $library.FullName
}

$build = Join-Path $PSScriptRoot 'build'
$test = Join-Path $build 'ntfs-source-tests.exe'
if (!(Test-Path -LiteralPath $test -PathType Leaf)) {
    throw 'Build the host test with make verify first.'
}
$image = Join-Path $build ('formatted-ntfs-{0}.raw' -f [Guid]::NewGuid())
$regularFile = [IO.File]::Open($image, 'CreateNew', 'ReadWrite', 'None')
try {
    try {
        $capacity = if ($Large) { 6GB } else { 64MB }
        $regularFile.SetLength($capacity)
        $geometry = [DiscUtils.Geometry]::new([long]$capacity, 16, 63, 512)
        $options = [DiscUtils.Ntfs.NtfsFormatOptions]::new()
        $boot = [byte[]]::new(8192)
        $boot[510] = 0x55
        $boot[511] = 0xaa
        $options.BootCode = $boot
        $fs = [DiscUtils.Ntfs.NtfsFileSystem]::Format($regularFile, 'CloudOS Test', $geometry, 0, $capacity / 512, $options)
        try {
            $fs.CreateDirectory('Images\Demo')
            for ($index = 0; $index -lt 96; $index++) {
                $fs.OpenFile(('Images\Demo\filler-{0:D3}.dat' -f $index), 'Create', 'Write').Dispose()
            }
            foreach ($name in @('Active.QCOW2', 'Parent.QCOW2')) {
                $path = "Images\Demo\$name"
                $expectedLength = 8192
                $file = $fs.OpenFile($path, 'Create', 'Write')
                try {
                    $buffer = [byte[]]::new(8192)
                    [Array]::Fill[byte]($buffer, 0x5c)
                    $file.Write($buffer, 0, $buffer.Length)
                    if ($Large -and $name -eq 'Active.QCOW2') {
                        $file.Position = 4GB + 4093
                        $marker = [byte[]]::new(16)
                        [Array]::Fill[byte]($marker, 0xd7)
                        $file.Write($marker, 0, $marker.Length)
                        $expectedLength = 4GB + 4093 + $marker.Length
                    }
                } finally {
                    $file.Dispose()
                }
                if ($fs.GetFileLength($path) -ne $expectedLength -or $fs.GetAttributes($path) -ne [IO.FileAttributes]::Archive) {
                    throw "Unexpected NTFS file size or attributes: $path"
                }
            }
        } finally {
            $fs.Dispose()
        }
    } finally {
        $regularFile.Dispose()
    }
    if ($Large) {
        & $test --large $image
    } else {
        & $test $image
    }
    if ($LASTEXITCODE -ne 0) {
        throw "Formatted NTFS host test failed: $LASTEXITCODE"
    }
} finally {
    Remove-Item -LiteralPath $image
}
