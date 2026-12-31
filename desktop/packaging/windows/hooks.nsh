; Copyright The Dagu Authors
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
;
; An AI agent that Dagu Desktop set up keeps dagu.exe running, as `dagu mcp`.
; Windows lets nobody overwrite or delete a running program, but lets it be
; renamed, so an install moves it to a .tmp file, which a later install or
; uninstall deletes once nothing runs it.

!define DAGU_REPLACING "DAGU_DESKTOP_REPLACING"
!define DAGU_CLI "$INSTDIR\bin"
!define DAGU_NOTICES "THIRD-PARTY-NOTICES.txt"
; Written by packaging/notices/generate.sh.
!define DAGU_NOTICES_FILE "${__FILEDIR__}\..\..\src-tauri\gen\notices\${DAGU_NOTICES}"

Var DaguPathCheckbox
Var DaguExitCode
Var DaguText
Var DaguTitle

; Sets DaguText to the text in the language of the installer, which NSIS
; takes from Windows, of those of Dagu Desktop, else in English. The hooks come
; before the installer loads its languages, so they pick their texts at
; run time rather than with LangString.
!macro DaguText en ja zh de fr
  ${If} $LANGUAGE = 1041
    StrCpy $DaguText "${ja}"
  ${ElseIf} $LANGUAGE = 2052
    StrCpy $DaguText "${zh}"
  ${ElseIf} $LANGUAGE = 1031
    StrCpy $DaguText "${de}"
  ${ElseIf} $LANGUAGE = 1036
    StrCpy $DaguText "${fr}"
  ${Else}
    StrCpy $DaguText "${en}"
  ${EndIf}
!macroend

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

; Makes room for a new dagu.exe, also while a program runs the present one.
!macro DaguMoveAside
  Delete "${DAGU_CLI}\*.tmp"
  ${If} ${FileExists} "${DAGU_CLI}\dagu.exe"
    ; A name that no file has, since older ones may still run.
    GetTempFileName $0 "${DAGU_CLI}"
    Delete "$0"
    Rename "${DAGU_CLI}\dagu.exe" "$0"
    Delete "$0"
  ${EndIf}
  ClearErrors
!macroend

!macro NSIS_HOOK_POSTINSTALL
  ; The uninstaller asks for its language unless the installer stored one,
  ; which Modern UI does only when its pages run, not in a silent install.
  ; A passive replacing install would then wait on that dialog.
  WriteRegStr HKCU "${MANUPRODUCTKEY}" "Installer Language" $LANGUAGE
  SetOutPath "${DAGU_CLI}"
  !insertmacro DaguMoveAside
  File "/oname=dagu.exe" "$%DAGU_BINARY%"
  ; Spec 110: this dagu follows the desktop profile, and Dagu Desktop
  ; updates it.
  FileOpen $0 "${DAGU_CLI}\desktop-profile" w
  FileClose $0
  FileOpen $0 "${DAGU_CLI}\install-owner" w
  FileWrite $0 "desktop$\n"
  FileClose $0
  SetOutPath "$INSTDIR"
  ; Settings opens them (src-tauri/src/tray/settings.rs).
  File "/oname=${DAGU_NOTICES}" "${DAGU_NOTICES_FILE}"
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
      !insertmacro DaguText \
        "Dagu Desktop could not remove its background service completely. Dagu may keep running in the background." \
        "Dagu Desktop はバックグラウンドサービスを完全には削除できませんでした。Dagu がバックグラウンドで動き続ける場合があります。" \
        "Dagu Desktop 未能完全移除其后台服务。Dagu 可能仍在后台运行。" \
        "Dagu Desktop konnte seinen Hintergrunddienst nicht vollständig entfernen. Dagu läuft möglicherweise im Hintergrund weiter." \
        "Dagu Desktop n’a pas pu supprimer entièrement son service d’arrière-plan. Dagu peut continuer à s’exécuter en arrière-plan."
      MessageBox MB_ICONEXCLAMATION "$DaguText" /SD IDOK
    ${EndIf}
    !insertmacro DaguRun "--remove-from-path"
    ; The app registers its ID for its notifications when it starts
    ; (src-tauri/src/notify/windows.rs).
    DeleteRegKey HKCU "Software\Classes\AppUserModelId\${BUNDLEID}"
    Delete "$INSTDIR\notification-icon.png"
  ${EndIf}
  Delete "$INSTDIR\${DAGU_NOTICES}"
  Delete "${DAGU_CLI}\*.tmp"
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
    !insertmacro DaguText "Command Line Tool" "コマンドラインツール" "命令行工具" "Befehlszeilenwerkzeug" "Outil en ligne de commande"
    StrCpy $DaguTitle $DaguText
    !insertmacro DaguText \
      "Run dagu in any terminal." \
      "どのターミナルからでも dagu を実行できます。" \
      "在任意终端中运行 dagu。" \
      "Führe dagu in jedem Terminal aus." \
      "Exécutez dagu dans n’importe quel terminal."
    !insertmacro MUI_HEADER_TEXT "$DaguTitle" "$DaguText"
    nsDialogs::Create 1018
    Pop $0
    !insertmacro DaguText \
      "Dagu Desktop includes dagu, the command line tool, which uses the same workflows and data as the app." \
      "Dagu Desktop にはコマンドラインツール dagu が含まれます。dagu はアプリと同じワークフローとデータを使います。" \
      "Dagu Desktop 包含命令行工具 dagu，它与应用使用相同的工作流和数据。" \
      "Dagu Desktop enthält dagu, das Befehlszeilenwerkzeug, das dieselben Abläufe und Daten wie die App verwendet." \
      "Dagu Desktop inclut dagu, l’outil en ligne de commande, qui utilise les mêmes workflows et données que l’application."
    ${NSD_CreateLabel} 0 0 100% 24u "$DaguText"
    Pop $0
    !insertmacro DaguText "Add dagu to PATH" "dagu を PATH に追加" "将 dagu 添加到 PATH" "dagu zum PATH hinzufügen" "Ajouter dagu au PATH"
    ${NSD_CreateCheckbox} 0 32u 100% 12u "$DaguText"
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
      !insertmacro DaguText \
        "Dagu Desktop could not change PATH." \
        "Dagu Desktop は PATH を変更できませんでした。" \
        "Dagu Desktop 无法更改 PATH。" \
        "Dagu Desktop konnte PATH nicht ändern." \
        "Dagu Desktop n’a pas pu modifier le PATH."
      MessageBox MB_ICONEXCLAMATION "$DaguText"
    ${EndIf}
  FunctionEnd
!macroend
