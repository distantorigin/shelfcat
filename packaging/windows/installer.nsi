; The Windows installer. build/release.go builds it. It installs for one person, so
; it doesn't need an administrator.
Unicode true
SetCompressor /SOLID lzma
RequestExecutionLevel user
Name "Shelfcat"
OutFile "${OUT}"
InstallDir "$LOCALAPPDATA\Programs\Shelfcat"
InstallDirRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Shelfcat" "InstallLocation"

!include MUI2.nsh
!include LogicLib.nsh
!include x64.nsh

Var OldCommand ; what starts Shelfcat at login

!define UNINSTALL "Software\Microsoft\Windows\CurrentVersion\Uninstall\Shelfcat"
; Shelfcat looks for this one too; see src/startup_windows.go.
!define RUN "Software\Microsoft\Windows\CurrentVersion\Run"

!define MUI_ICON "${FROM}\icon.ico"
!define MUI_UNICON "${FROM}\icon.ico"
!define MUI_COMPONENTSPAGE_NODESC
!define MUI_WELCOMEPAGE_TEXT "Shelfcat joins your friends' Audiobookshelf servers into one searchable library.$\r$\n$\r$\nIf Shelfcat is already running, this stops it first. Your friends and settings are kept."
!define MUI_COMPONENTSPAGE_TEXT_TOP "Friends can only reach your books while Shelfcat is running, so it's best to let it start automatically. It runs in the background."
!define MUI_FINISHPAGE_TEXT "To open Shelfcat's page later, choose Shelfcat in the Start menu."
!define MUI_FINISHPAGE_RUN
!define MUI_FINISHPAGE_RUN_TEXT "Open Shelfcat now"
!define MUI_FINISHPAGE_RUN_FUNCTION OpenShelfcat
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Function OpenShelfcat
  ExecShell "open" "$SMPROGRAMS\Shelfcat.lnk"
FunctionEnd

; conhost --headless runs Shelfcat without a black window. The real System32
; has it, but 32-bit programs like this one are shown another by default.
!macro Shortcut FILE ARGS
  ${DisableX64FSRedirection}
  CreateShortCut "${FILE}" "$WINDIR\System32\conhost.exe" '--headless "$INSTDIR\shelfcat.exe" --dialog ${ARGS}' "$INSTDIR\shelfcat.ico"
  ${EnableX64FSRedirection}
!macroend

Section "Shelfcat (required)"
  SectionIn RO
  ; Whichever copy is running, wherever it is, it uses the same folder of keys.
  InitPluginsDir
  File "/oname=$PLUGINSDIR\shelfcat.exe" "${FROM}\shelfcat.exe"
  DetailPrint "Stopping Shelfcat if it's running..."
  nsExec::Exec '"$PLUGINSDIR\shelfcat.exe" stop'
  Pop $0
  Sleep 1500

  SetOutPath "$INSTDIR"
  ${For} $1 1 20
    ClearErrors
    Delete "$INSTDIR\shelfcat.exe"
    ${IfNot} ${FileExists} "$INSTDIR\shelfcat.exe"
      ${Break}
    ${EndIf}
    Sleep 500
  ${Next}
  File "${FROM}\shelfcat.exe"
  File "/oname=shelfcat.ico" "${FROM}\icon.ico"
  File "${FROM}\README.md"
  RMDir /r "$INSTDIR\docs" ; an earlier version may have had other guides
  File /r "${FROM}\docs"
  File "${FROM}\LICENSE.txt"
  File "${FROM}\Third-party licenses.txt"

  ; The next section puts this back, unless it was turned off just now.
  DeleteRegValue HKCU "${RUN}" "Shelfcat"

  !insertmacro Shortcut "$SMPROGRAMS\Shelfcat.lnk" ""
  !insertmacro Shortcut "$SMPROGRAMS\Forgot Shelfcat password.lnk" "reset-login"

  WriteUninstaller "$INSTDIR\uninstall.exe"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayName" "Shelfcat"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL}" "DisplayIcon" "$INSTDIR\shelfcat.ico"
  WriteRegStr HKCU "${UNINSTALL}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINSTALL}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINSTALL}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL}" "NoRepair" 1
SectionEnd

Section "Start automatically when I log in" Startup
  ; Shelfcat may have added options, such as --port.
  StrCpy $0 'conhost.exe --headless "$INSTDIR\shelfcat.exe" '
  StrLen $1 $0
  StrCpy $2 $OldCommand $1
  ${If} $2 != $0
    StrCpy $OldCommand '$0up'
  ${EndIf}
  WriteRegStr HKCU "${RUN}" "Shelfcat" $OldCommand
SectionEnd

Section "Desktop shortcut" Desktop
  !insertmacro Shortcut "$DESKTOP\Shelfcat.lnk" ""
SectionEnd

; When updating, keep what was chosen before, or turned off since.
Function .onInit
  ReadRegStr $OldCommand HKCU "${RUN}" "Shelfcat"
  ReadRegStr $0 HKCU "${UNINSTALL}" "InstallLocation"
  ${If} $0 != ""
    ReadRegStr $0 HKCU "${RUN}" "Shelfcat"
    ${If} $0 == ""
      !insertmacro UnselectSection ${Startup}
    ${EndIf}
    ${IfNot} ${FileExists} "$DESKTOP\Shelfcat.lnk"
      !insertmacro UnselectSection ${Desktop}
    ${EndIf}
  ${EndIf}
FunctionEnd

Section "Uninstall"
  nsExec::Exec '"$INSTDIR\shelfcat.exe" stop'
  Pop $0
  Sleep 1500
  DeleteRegValue HKCU "${RUN}" "Shelfcat"
  DeleteRegKey HKCU "${UNINSTALL}"
  Delete "$SMPROGRAMS\Shelfcat.lnk"
  Delete "$SMPROGRAMS\Forgot Shelfcat password.lnk"
  Delete "$DESKTOP\Shelfcat.lnk"
  ${For} $1 1 20
    Delete "$INSTDIR\shelfcat.exe"
    ${IfNot} ${FileExists} "$INSTDIR\shelfcat.exe"
      ${Break}
    ${EndIf}
    Sleep 500
  ${Next}
  Delete "$INSTDIR\shelfcat.ico"
  Delete "$INSTDIR\README.md"
  RMDir /r "$INSTDIR\docs"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\Third-party licenses.txt"
  Delete "$INSTDIR\uninstall.exe"
  RMDir "$INSTDIR"
  DetailPrint "Your friends list and settings are still in $APPDATA\shelfcat."
SectionEnd
