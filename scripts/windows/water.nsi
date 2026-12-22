; Water Windows Installer (NSIS 3, user-level, no UAC required)
; Required defines:
;   APP_NAME       e.g. "Water" or "Water Dev"
;   APP_DIR_NAME   e.g. "Water" or "Water Dev"
;   EXE_NAME       e.g. "water.exe" or "water-dev.exe"
;   APP_VERSION    e.g. "0.4.57"
;   APP_ARCH       e.g. "amd64" or "arm64"
;   UNINSTALL_KEY  e.g. "Water" or "Water-Dev"
;   STAGE_DIR      path containing ${EXE_NAME}, payload-manifest.json, Licenses\, skills\
;   OUT_FILE       output setup .exe path
; Optional defines:
;   ICON_FILE      path to .ico file

Unicode True
!include "MUI2.nsh"
!include "FileFunc.nsh"
!include "LogicLib.nsh"
!include "WinMessages.nsh"

Name "${APP_NAME} ${APP_VERSION} (${APP_ARCH})"
OutFile "${OUT_FILE}"
InstallDir "$LOCALAPPDATA\Programs\${APP_DIR_NAME}"
InstallDirRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${UNINSTALL_KEY}" "InstallLocation"
RequestExecutionLevel user
SetCompressor /SOLID lzma

!ifdef ICON_FILE
  !define MUI_ICON "${ICON_FILE}"
  !define MUI_UNICON "${ICON_FILE}"
!endif

!define MUI_ABORTWARNING
!define MUI_FINISHPAGE_RUN "$INSTDIR\${EXE_NAME}"
!define MUI_FINISHPAGE_RUN_TEXT "Launch ${APP_NAME}"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"
!insertmacro MUI_LANGUAGE "SimpChinese"

!define ENV_KEY "Environment"
!define UNINST_REG "Software\Microsoft\Windows\CurrentVersion\Uninstall\${UNINSTALL_KEY}"

Section "${APP_NAME} (required)" SecCore
  SectionIn RO
  SetOutPath "$INSTDIR"

  File "${STAGE_DIR}\${EXE_NAME}"
  File "${STAGE_DIR}\payload-manifest.json"
  !ifdef ICON_FILE
    File "/oname=water.ico" "${ICON_FILE}"
  !endif
  SetOutPath "$INSTDIR\Licenses"
  File /r "${STAGE_DIR}\Licenses\*.*"
  SetOutPath "$INSTDIR\skills"
  File /r "${STAGE_DIR}\skills\*.*"
  SetOutPath "$INSTDIR"

  WriteUninstaller "$INSTDIR\Uninstall.exe"

  CreateDirectory "$SMPROGRAMS\${APP_NAME}"
  !ifdef ICON_FILE
    CreateShortCut "$SMPROGRAMS\${APP_NAME}\${APP_NAME}.lnk" "$INSTDIR\${EXE_NAME}" "" "$INSTDIR\water.ico" 0
  !else
    CreateShortCut "$SMPROGRAMS\${APP_NAME}\${APP_NAME}.lnk" "$INSTDIR\${EXE_NAME}" "" "$INSTDIR\${EXE_NAME}" 0
  !endif
  CreateShortCut "$SMPROGRAMS\${APP_NAME}\Uninstall ${APP_NAME}.lnk" "$INSTDIR\Uninstall.exe"

  WriteRegStr HKCU "${UNINST_REG}" "DisplayName" "${APP_NAME}"
  WriteRegStr HKCU "${UNINST_REG}" "DisplayVersion" "${APP_VERSION}"
  WriteRegStr HKCU "${UNINST_REG}" "Publisher" "SurTeam"
  WriteRegStr HKCU "${UNINST_REG}" "InstallLocation" "$INSTDIR"
  !ifdef ICON_FILE
    WriteRegStr HKCU "${UNINST_REG}" "DisplayIcon" "$INSTDIR\water.ico"
  !else
    WriteRegStr HKCU "${UNINST_REG}" "DisplayIcon" "$INSTDIR\${EXE_NAME},0"
  !endif
  WriteRegStr HKCU "${UNINST_REG}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${UNINST_REG}" "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
  WriteRegDWORD HKCU "${UNINST_REG}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINST_REG}" "NoRepair" 1

  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKCU "${UNINST_REG}" "EstimatedSize" "$0"
SectionEnd

Section "Desktop Shortcut" SecDesktop
  !ifdef ICON_FILE
    CreateShortCut "$DESKTOP\${APP_NAME}.lnk" "$INSTDIR\${EXE_NAME}" "" "$INSTDIR\water.ico" 0
  !else
    CreateShortCut "$DESKTOP\${APP_NAME}.lnk" "$INSTDIR\${EXE_NAME}" "" "$INSTDIR\${EXE_NAME}" 0
  !endif
SectionEnd

Section "Add to User PATH" SecPath
  ReadRegStr $0 HKCU "${ENV_KEY}" "Path"
  ${If} $0 == ""
    WriteRegExpandStr HKCU "${ENV_KEY}" "Path" "$INSTDIR"
  ${Else}
    StrCpy $1 ";$0;"
    StrCpy $2 ";$INSTDIR;"
    StrLen $3 $2
    StrCpy $4 0
    StrCpy $5 0
    ${Do}
      StrCpy $6 $1 $3 $4
      ${If} $6 == ""
        ${ExitDo}
      ${EndIf}
      ${If} $6 == $2
        StrCpy $5 1
        ${ExitDo}
      ${EndIf}
      IntOp $4 $4 + 1
    ${Loop}
    ${If} $5 == 0
      WriteRegExpandStr HKCU "${ENV_KEY}" "Path" "$0;$INSTDIR"
    ${EndIf}
  ${EndIf}
  SendMessage ${HWND_BROADCAST} ${WM_WININICHANGE} 0 "STR:Environment" /TIMEOUT=2000
SectionEnd

Section "Uninstall"
  Delete "$INSTDIR\${EXE_NAME}"
  Delete "$INSTDIR\payload-manifest.json"
  Delete "$INSTDIR\water.ico"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir /r "$INSTDIR\Licenses"
  RMDir /r "$INSTDIR\skills"
  RMDir "$INSTDIR"

  Delete "$DESKTOP\${APP_NAME}.lnk"
  Delete "$SMPROGRAMS\${APP_NAME}\${APP_NAME}.lnk"
  Delete "$SMPROGRAMS\${APP_NAME}\Uninstall ${APP_NAME}.lnk"
  RMDir "$SMPROGRAMS\${APP_NAME}"

  DeleteRegKey HKCU "${UNINST_REG}"

  ; Remove $INSTDIR from user PATH if present
  ReadRegStr $0 HKCU "${ENV_KEY}" "Path"
  ${If} $0 != ""
    StrCpy $1 ""
    StrCpy $2 "$0;"
    ${Do}
      StrLen $3 $2
      ${If} $3 == 0
        ${ExitDo}
      ${EndIf}
      StrCpy $4 0
      ${Do}
        StrCpy $5 $2 1 $4
        ${If} $5 == ";"
          ${ExitDo}
        ${EndIf}
        ${If} $5 == ""
          ${ExitDo}
        ${EndIf}
        IntOp $4 $4 + 1
      ${Loop}
      StrCpy $6 $2 $4
      IntOp $4 $4 + 1
      StrCpy $2 $2 "" $4
      ${If} $6 != ""
      ${AndIf} $6 != "$INSTDIR"
        ${If} $1 == ""
          StrCpy $1 $6
        ${Else}
          StrCpy $1 "$1;$6"
        ${EndIf}
      ${EndIf}
    ${Loop}
    WriteRegExpandStr HKCU "${ENV_KEY}" "Path" "$1"
    SendMessage ${HWND_BROADCAST} ${WM_WININICHANGE} 0 "STR:Environment" /TIMEOUT=2000
  ${EndIf}
SectionEnd
