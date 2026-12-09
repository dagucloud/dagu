; Copyright (C) 2026 Yota Hamada
; SPDX-License-Identifier: GPL-3.0-or-later

; Hooks of the per-user installer of Dagu Desktop for Windows (RFC 033),
; which Tauri's NSIS template includes before its pages. They ship dagu.exe
; for the command line, offer to add it to PATH, and have the uninstaller
; stop Dagu and remove its background service.
;
;   DAGU_BINARY  the dagu.exe to ship, built for the installer's architecture
;
; An installer that finds Dagu Desktop installed may run the old uninstaller
; before it installs. It marks that run as a replacement through the
; environment, which the uninstaller inherits, since Tauri builds the
; uninstaller's command line; the uninstaller then keeps the service for the
; new app to take over.

!define DAGU_REPLACING "DAGU_DESKTOP_REPLACING"
!define DAGU_CLI "$INSTDIR\bin"

Var DaguPathCheckbox
Var DaguExitCode

!define MUI_CUSTOMFUNCTION_GUIINIT DaguMarkReplacing

Function DaguMarkReplacing
  System::Call 'kernel32::SetEnvironmentVariableW(w "${DAGU_REPLACING}", w "1")'
FunctionEnd

; Runs the app with a command of src-tauri/src/service/installer.rs, and
; sets DaguExitCode to its exit code, or to "error" when it did not run.
!macro DaguRun command
  ClearErrors
  ExecWait '"$INSTDIR\${MAINBINARYNAME}.exe" ${command}' $DaguExitCode
  ${If} ${Errors}
    StrCpy $DaguExitCode "error"
  ${EndIf}
!macroend

!macro NSIS_HOOK_POSTINSTALL
  SetOutPath "${DAGU_CLI}"
  File "/oname=dagu.exe" "$%DAGU_BINARY%"
  ; Spec 110: this dagu follows the desktop profile, and Dagu Desktop
  ; updates it.
  FileOpen $0 "${DAGU_CLI}\desktop-profile" w
  FileClose $0
  FileOpen $0 "${DAGU_CLI}\install-owner" w
  FileWrite $0 "desktop$\n"
  FileClose $0
  SetOutPath "$INSTDIR"
  ; Installs without the command line page below add dagu to PATH; updates
  ; keep the choice made before.
  ${If} $UpdateMode <> 1
    ${If} ${Silent}
    ${OrIf} $PassiveMode = 1
      !insertmacro DaguRun "--add-to-path"
    ${EndIf}
  ${EndIf}
!macroend

!macro NSIS_HOOK_PREUNINSTALL
  ; The app closes before anything changes, so that declining to close it
  ; leaves the service as it was.
  Call un.DaguCloseApp
  ReadEnvStr $0 "${DAGU_REPLACING}"
  ${If} $UpdateMode <> 1
  ${AndIf} $0 != "1"
    !insertmacro DaguRun "--uninstall-service"
    ${If} $DaguExitCode != 0
      MessageBox MB_ICONEXCLAMATION "Dagu Desktop could not remove its background service completely. Dagu may keep running in the background." /SD IDOK
    ${EndIf}
    !insertmacro DaguRun "--remove-from-path"
  ${EndIf}
  Delete "${DAGU_CLI}\dagu.exe"
  Delete "${DAGU_CLI}\desktop-profile"
  Delete "${DAGU_CLI}\install-owner"
  RMDir "${DAGU_CLI}"
!macroend

; The command line page, after the files are installed. The functions of
; the hooks are defined here, where the template's variables and macros
; are.
!macro NSIS_HOOK_PREFINISHPAGE
  Page custom DaguPathPage DaguPathPageLeave

  ; Labels are unique only within a function, so the template's check of the
  ; uninstall section can follow this one.
  Function un.DaguCloseApp
    !insertmacro CheckIfAppIsRunning "$INSTDIR\${MAINBINARYNAME}.exe" "${PRODUCTNAME}"
  FunctionEnd

  Function DaguPathPage
    ${If} $PassiveMode = 1
    ${OrIf} $UpdateMode = 1
      Abort
    ${EndIf}
    !insertmacro MUI_HEADER_TEXT "Command Line Tool" "Run dagu in any terminal."
    nsDialogs::Create 1018
    Pop $0
    ${NSD_CreateLabel} 0 0 100% 24u "Dagu Desktop includes dagu, the command line tool, which uses the same workflows and data as the app."
    Pop $0
    ${NSD_CreateCheckbox} 0 32u 100% 12u "Add dagu to PATH"
    Pop $DaguPathCheckbox
    ${NSD_Check} $DaguPathCheckbox
    nsDialogs::Show
  FunctionEnd

  Function DaguPathPageLeave
    ${NSD_GetState} $DaguPathCheckbox $0
    ${If} $0 = ${BST_CHECKED}
      !insertmacro DaguRun "--add-to-path"
    ${Else}
      !insertmacro DaguRun "--remove-from-path"
    ${EndIf}
    ${If} $DaguExitCode != 0
      MessageBox MB_ICONEXCLAMATION "Dagu Desktop could not change PATH."
    ${EndIf}
  FunctionEnd
!macroend
