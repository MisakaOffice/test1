Unicode true
!include "x64.nsh"
!if "${PRODUCT}" == "cluster"
  !define LABEL "CloudOS Cluster"
  !define DAEMON "cluster-server"
!else
  !define LABEL "CloudOS Guestool"
  !define DAEMON "guestool-windows"
!endif
!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\CloudOS-${PRODUCT}"

Name "${LABEL} ${VERSION}"
OutFile "${OUTPUT}"
RequestExecutionLevel admin
SetCompressor zlib
SetDateSave off
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

Function .onInit
  ${IfNot} ${RunningX64}
    MessageBox MB_ICONSTOP|MB_OK "64-bit Windows is required." /SD IDOK
    Abort
  ${EndIf}
  StrCpy $INSTDIR "$PROGRAMFILES64\CloudOS\${PRODUCT}"
  MessageBox MB_YESNO|MB_ICONQUESTION "Install ${LABEL} ${VERSION} to $INSTDIR for all users?" /SD IDYES IDYES confirm
  Abort
  confirm:
FunctionEnd

Section
  SetRegView 64
  SetShellVarContext all
  SetOutPath "$INSTDIR"
  File "${STAGE}\${DAEMON}.exe"
  File "${STAGE}\${PRODUCT}ctl.exe"
  File "${STAGE}\${PRODUCT}-desktop.exe"
  !if "${PRODUCT}" == "cluster"
    SetOutPath "$INSTDIR\netboot"
    File "${STAGE}\netboot\ipxe.efi"
    File "${STAGE}\netboot\undionly.kpxe"
    SetOutPath "$INSTDIR\ipxe"
    File "${STAGE}\ipxe\COPYING"
    File "${STAGE}\ipxe\COPYING.GPLv2"
    File "${STAGE}\ipxe\COPYING.UBDL"
    File "${STAGE}\ipxe\copyright"
    File "${STAGE}\ipxe\SOURCE.txt"
    File "${STAGE}\ipxe\${IPXE_BASE}.orig.tar.xz"
    File "${STAGE}\ipxe\${IPXE_BASE}-1.dsc"
    File "${STAGE}\ipxe\${IPXE_BASE}-1.debian.tar.xz"
    SetOutPath "$INSTDIR"
  !endif
  !if "${PRODUCT}" == "guestool"
    File "..\guestool\packaging\windows-service-install.ps1"
    File "..\guestool\packaging\agent.example.json"
    IfSilent noagent
    ReadRegStr $1 HKLM "SYSTEM\CurrentControlSet\Services\TCIGuestool" "ImagePath"
    StrCmp $1 "" 0 noagent
    MessageBox MB_YESNO|MB_ICONQUESTION "Enable Guestool on this PC? The service will start at boot and request approval from the local network manager. Only enable on a trusted network." /SD IDNO IDNO noagent
    ${DisableX64FSRedirection}
    ExecWait '"$SYSDIR\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -File "$INSTDIR\windows-service-install.ps1" -BinaryPath "$INSTDIR\guestool-windows.exe"' $0
    ${EnableX64FSRedirection}
    IfErrors agenterror
    StrCmp $0 0 noagent
    agenterror:
    MessageBox MB_ICONEXCLAMATION|MB_OK "Guestool service setup was not confirmed. Check Windows service status and script policy. See the manual setup instructions."
    noagent:
    MessageBox MB_YESNO|MB_ICONQUESTION "Start Guestool Desktop in the system tray when users sign in?" /SD IDNO IDNO noautostart
    CreateShortcut "$SMSTARTUP\CloudOS Guestool.lnk" "$INSTDIR\guestool-desktop.exe" "-tray"
    noautostart:
  !endif
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateShortcut "$SMPROGRAMS\${LABEL}.lnk" "$INSTDIR\${PRODUCT}-desktop.exe"
  WriteRegStr HKLM "${UNINSTALL}" "DisplayName" "${LABEL}"
  WriteRegStr HKLM "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKLM "${UNINSTALL}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKLM "${UNINSTALL}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKLM "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKLM "${UNINSTALL}" "NoRepair" 1
SectionEnd

Section "Uninstall"
  SetRegView 64
  SetShellVarContext all
  StrCpy $INSTDIR "$PROGRAMFILES64\CloudOS\${PRODUCT}"
  !if "${PRODUCT}" == "guestool"
    ReadRegStr $1 HKLM "SYSTEM\CurrentControlSet\Services\TCIGuestool" "ImagePath"
    StrCmp $1 "" unregistered
    MessageBox MB_ICONSTOP|MB_OK "Stop and unregister the TCIGuestool service before uninstalling Guestool." /SD IDOK
    Abort
    unregistered:
  !endif
  Delete "$SMPROGRAMS\${LABEL}.lnk"
  !if "${PRODUCT}" == "cluster"
    Delete "$INSTDIR\netboot\ipxe.efi"
    Delete "$INSTDIR\netboot\undionly.kpxe"
    RMDir "$INSTDIR\netboot"
    Delete "$INSTDIR\ipxe\COPYING"
    Delete "$INSTDIR\ipxe\COPYING.GPLv2"
    Delete "$INSTDIR\ipxe\COPYING.UBDL"
    Delete "$INSTDIR\ipxe\copyright"
    Delete "$INSTDIR\ipxe\SOURCE.txt"
    Delete "$INSTDIR\ipxe\${IPXE_BASE}.orig.tar.xz"
    Delete "$INSTDIR\ipxe\${IPXE_BASE}-1.dsc"
    Delete "$INSTDIR\ipxe\${IPXE_BASE}-1.debian.tar.xz"
    RMDir "$INSTDIR\ipxe"
  !endif
  !if "${PRODUCT}" == "guestool"
    Delete "$SMSTARTUP\CloudOS Guestool.lnk"
    Delete "$INSTDIR\windows-service-install.ps1"
    Delete "$INSTDIR\agent.example.json"
  !endif
  Delete "$INSTDIR\${PRODUCT}-desktop.exe"
  Delete "$INSTDIR\${PRODUCT}ctl.exe"
  Delete "$INSTDIR\${DAEMON}.exe"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKLM "${UNINSTALL}"
SectionEnd
