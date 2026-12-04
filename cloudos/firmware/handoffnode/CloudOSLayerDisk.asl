DefinitionBlock ("", "SSDT", 2, "CLOUDO", "CLDLYR01", 1)
{
    Scope (\_SB)
    {
        Device (CLDS)
        {
            Name (_HID, "CLOS0001")
            Name (_UID, Zero)
            Name (_STA, 0x0F)
        }
    }
}
